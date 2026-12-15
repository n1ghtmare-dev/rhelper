package agent

import "testing"

func TestNeedsDetach(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	for _, tc := range []struct {
		name  string
		inJob bool
		env   map[string]string
		want  bool
	}{
		{"exec op, in job", true, map[string]string{EnvExec: "1"}, true},
		{"exec op, job not set up", false, map[string]string{EnvExec: "1"}, false},
		{"installer in some other job (terminal, PCA)", true, nil, false},
		{"plain console", false, nil, false},
		{"relaunched copy", true, map[string]string{EnvExec: "1", EnvDetached: "1"}, false},
		{"relaunched copy, out of job", false, map[string]string{EnvDetached: "1"}, false},
	} {
		if got := NeedsDetach(tc.inJob, env(tc.env)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
