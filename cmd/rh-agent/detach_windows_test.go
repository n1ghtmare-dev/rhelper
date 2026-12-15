package main

import (
	"slices"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
)

func TestWithoutEnv(t *testing.T) {
	env := []string{"PATH=x", "RHELPER_EXEC=1", "rhelper_exec=1", "RHELPER_EXECX=1", "TEMP=y"}
	got := withoutEnv(env, agent.EnvExec)
	want := []string{"PATH=x", "RHELPER_EXECX=1", "TEMP=y"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if env[1] != "RHELPER_EXEC=1" {
		t.Error("input modified")
	}
}

// TestMaybeDetachOutsideExec: a plain run (no exec marker) carries on here.
func TestMaybeDetachOutsideExec(t *testing.T) {
	t.Setenv(agent.EnvExec, "")
	t.Setenv(agent.EnvDetached, "")
	if err := maybeDetach("service-uninstall", `C:\x\config.json`, "bg"); err != nil {
		t.Fatalf("maybeDetach = %v, want nil", err)
	}
}
