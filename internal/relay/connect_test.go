package relay

import (
	"strings"
	"testing"
	"time"
)

func TestOnePromptConnection(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	now := time.Now()
	s.now = func() time.Time { return now }
	browser := testBrowser{t: t, s: s}
	browser.register("test@example.org")
	other := testBrowser{t: t, s: s}
	other.do("POST", "/account/auth/login", map[string]string{"login": "test@example.org", "password": testPassword}, 200)
	ai := testBrowser{t: t, s: s}
	const create = "/account/settings/invite"
	const status = "/account/link/status"
	const request = "/account/link/request"
	const approve = "/account/settings/approve"
	const wait = "/account/link/wait"
	newRequest := func() map[string]string {
		id := browser.json("POST", create, nil)["id"].(string)
		return map[string]string{"id": id, "client": "codex", "platform": "windows"}
	}
	ai.do("POST", create, nil, 401)
	first := newRequest()
	q := newRequest()
	ai.do("POST", request, first, 410)
	guide := ai.do("GET", "/connect/"+q["id"], nil, 200)
	if !strings.Contains(guide, "--invite "+q["id"]) || strings.Contains(guide, "%!") {
		t.Fatal("invalid instructions")
	}
	if browser.json("POST", status, q)["name"] != "" {
		t.Fatal("link preview claimed invitation")
	}
	grant := ai.json("POST", request, q)
	ai.token = grant["token"].(string)
	ai.do("POST", request, q, 409)
	ai.do("GET", "/api/devices", nil, 401)
	ai.do("POST", wait, q, 200)
	other.do("POST", wait, q, 403)
	other.do("POST", status, q, 403)
	info := browser.json("POST", status, q)
	if info["name"] != "Codex · Windows" || info["code"] != grant["code"] || info["token"] != nil {
		t.Fatal("bad confirmation")
	}
	browser.do("POST", approve, q, 400)
	q["code"] = grant["code"].(string)
	other.do("POST", approve, q, 400)
	ai.do("POST", approve, q, 401)
	if strings.Contains(browser.do("POST", approve, q, 200), ai.token) {
		t.Fatal("browser received key")
	}
	ai.do("POST", wait, q, 410)
	browser.do("POST", approve, q, 400)
	ai.do("GET", "/api/devices", nil, 200)
	keys := browser.json("GET", "/account/info", nil)["keys"].([]any)
	if len(keys) != 1 {
		t.Fatal("expected one key")
	}
	browser.do("POST", "/account/settings/revoke", map[string]any{"id": keys[0].(map[string]any)["ID"]}, 200)
	ai.do("GET", "/api/devices", nil, 401)
	q = newRequest()
	q["code"] = ai.json("POST", request, q)["code"].(string)
	browser.do("POST", "/account/link/cancel", q, 200)
	browser.do("POST", approve, q, 400)
	q = newRequest()
	q["code"] = ai.json("POST", request, q)["code"].(string)
	now = now.Add(11 * time.Minute)
	browser.do("POST", approve, q, 400)
	browser.do("POST", status, q, 410)
}
