package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

func TestUnpair(t *testing.T) {
	env := relaytest.Start(t)
	id, secret := env.AddDevice(t, "pc")
	cfg := Config{RelayURL: env.URL + "/", DeviceID: id, Secret: secret}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := Unpair(ctx, cfg); err != nil {
		t.Fatalf("Unpair: %v", err)
	}
	if _, ok := env.Srv.Store().ByID(id); ok {
		t.Fatal("device still on the relay after Unpair")
	}
	// Second time the relay no longer knows the secret.
	if err := Unpair(ctx, cfg); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("Unpair again: %v, want ErrUnknownDevice", err)
	}
	// Relay offline: an error, quickly.
	env.HS.Close()
	if err := Unpair(ctx, cfg); err == nil || errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("Unpair offline: %v", err)
	}
}
