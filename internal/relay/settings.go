package relay

import (
	"encoding/base32"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Accounts
	data := map[string]any{"email": cfg.mailEnabled(), "google": cfg.GoogleID != "" && cfg.GoogleSecret != "", "telegram": cfg.TelegramID != "" && cfg.TelegramSecret != "", "owner": s.cfg.AdminPassword != "", "url": cfg.PublicURL}
	p, ok := s.identity(r, true)
	if ok {
		err := s.viewAccount(func(b *bolt.Bucket) error {
			a, e := user(b, p.Owner)
			if e != nil {
				return e
			}
			data["label"] = a.Label
			data["id"] = p.Owner
			data["factor"] = a.Factor != ""
			data["events"] = a.Events
			keys := []accessKey{}
			for _, k := range a.Keys {
				if k.Expires.After(s.now()) {
					k.Digest = ""
					keys = append(keys, k)
				}
			}
			data["keys"] = keys
			grants := []grant{}
			for _, g := range a.Grants {
				if g.Expires.After(s.now()) && g.Guest != p.Owner {
					if d, ok := s.store.ByID(g.Device); ok && d.Owner == p.Owner {
						grants = append(grants, g)
					}
				}
			}
			data["grants"] = grants
			return nil
		})
		if err != nil {
			writeError(w, 503, "Не удалось открыть кабинет")
			return
		}
	}
	writeJSON(w, 200, data)
}
func dropKeys(b *bolt.Bucket, a *account) error {
	for _, k := range a.Keys {
		if err := b.Delete([]byte("api:" + k.Digest)); err != nil {
			return err
		}
	}
	a.Keys = nil
	return nil
}
func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.identity(r, true)
	if !ok || r.Header.Get("X-RHelper") != "web" {
		writeError(w, 401, "Войдите заново")
		return
	}
	if !s.allow("settings:"+p.Owner, 30, time.Minute) {
		writeError(w, 429, "Подождите минуту")
		return
	}
	var v struct {
		Name, ID, Code, Device, Guest string
		Minutes                       int
	}
	if !readJSON(w, r, &v) {
		return
	}
	method := r.PathValue("method")
	out := map[string]string{}
	now := s.now()
	sid := "session:" + HashSecret(cookie(r, sessionName))
	err := s.update(func(b *bolt.Bucket) error {
		a, e := user(b, p.Owner)
		var current ticket
		if e != nil || json.Unmarshal(b.Get([]byte(sid)), &current) != nil || current.Owner != p.Owner || current.Revision != a.Revision || !current.Expires.After(now) {
			return errDenied
		}
		switch method {
		case "invite":
			id := s.newInvite(sid)
			if id == "" {
				return errDenied
			}
			out["id"] = id
			return nil
		case "key", "approve":
			name := strings.TrimSpace(v.Name)
			a.Keys = slices.DeleteFunc(a.Keys, func(k accessKey) bool { return !k.Expires.After(now) })
			if len(a.Keys) >= 25 {
				return errDenied
			}
			var digest string
			if method == "approve" {
				invite, ok := s.approveInvite(sid, v.ID, v.Code)
				if !ok {
					return errDenied
				}
				name, digest = invite.name, invite.digest
				method = "key"
			} else {
				if name == "" || len(name) > 100 {
					return errDenied
				}
				out["token"], digest = NewToken()
			}
			k := accessKey{randomHex(8), name, digest, now.Add(90 * 24 * time.Hour)}
			if e := saveTicket(b, "api:"+digest, ticket{p.Owner, "MCP " + k.Name, a.Revision, k.Expires}); e != nil {
				return e
			}
			a.Keys = append(a.Keys, k)
			v.Device = k.ID
		case "revoke":
			i := slices.IndexFunc(a.Keys, func(k accessKey) bool { return k.ID == v.ID })
			if i < 0 {
				return errDenied
			}
			if err := b.Delete([]byte("api:" + a.Keys[i].Digest)); err != nil {
				return err
			}
			a.Keys = slices.Delete(a.Keys, i, i+1)
			v.Device = v.ID
		case "logout-all":
			a.Revision++
			if e := dropKeys(b, &a); e != nil {
				return e
			}
		case "factor-start":
			if a.Factor != "" {
				return errDenied
			}
			secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(randomToken(20)))
			if !s.remember("setup:"+sid, secret, p.Owner) {
				return errDenied
			}
			out["secret"] = secret
			return nil
		case "factor-enable", "factor-disable":
			if method == "factor-enable" {
				ch, ok := s.consume("setup:"+sid, "")
				if !ok || ch.Owner != p.Owner || a.Factor != "" {
					return errDenied
				}
				a.Factor = ch.Value
			} else if a.Factor == "" {
				return errDenied
			}
			if !a.checkFactor(v.Code, now) {
				return errDenied
			}
			if method == "factor-enable" {
				out["recovery"] = randomToken(24)
				a.Recovery = HashSecret(out["recovery"])
			} else {
				a.Factor = ""
				a.Recovery = ""
				a.LastStep = 0
			}
			a.Revision++
			if e := dropKeys(b, &a); e != nil {
				return e
			}
			if e := saveTicket(b, sid, ticket{p.Owner, "web", a.Revision, now.Add(12 * time.Hour)}); e != nil {
				return e
			}
		case "share", "unshare":
			if v.Guest == "" || p.Owner == v.Guest || len(v.Guest) != 32 {
				return errDenied
			}
			d, ok := s.store.ByID(v.Device)
			if !ok || d.Owner != p.Owner {
				return errDenied
			}
			guest, e := user(b, v.Guest)
			if e != nil {
				return errDenied
			}
			remove := func(g grant) bool { return !g.Expires.After(now) || g.Guest == v.Guest && g.Device == v.Device }
			a.Grants = slices.DeleteFunc(a.Grants, remove)
			guest.Grants = slices.DeleteFunc(guest.Grants, remove)
			if method == "share" {
				if v.Minutes < 1 || v.Minutes > 1440 || len(a.Grants) >= 50 || len(guest.Grants) >= 100 {
					return errDenied
				}
				g := grant{v.Device, v.Guest, now.Add(time.Duration(v.Minutes) * time.Minute)}
				a.Grants = append(a.Grants, g)
				guest.Grants = append(guest.Grants, g)
			}
			guest.log(now, method, v.Device)
			if e = saveUser(b, v.Guest, guest); e != nil {
				return e
			}
		default:
			return errDenied
		}
		a.log(now, method, v.Device)
		return saveUser(b, p.Owner, a)
	})
	if err != nil {
		if r.PathValue("method") == "approve" || r.PathValue("method") == "invite" {
			writeError(w, 400, "Запрос устарел или достигнут лимит ключей. Проверьте ключи в кабинете и создайте новую команду.")
			return
		}
		writeError(w, 400, "Проверьте данные и срок кода. Для настройки 2FA запросите новый ключ.")
		return
	}
	if method == "logout-all" {
		putCookie(w, sessionName, "", -1)
	}
	writeJSON(w, 200, out)
}
