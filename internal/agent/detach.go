package agent

// Environment markers for "rh-agent service-install/-uninstall run by Claude
// through the exec op" (Windows: the exec job is killed when the service
// stops, taking the installer with it).
const (
	// EnvExec is set by the exec op for the command it starts; children
	// inherit it.
	EnvExec = "RHELPER_EXEC"
	// EnvDetached marks the background copy of service-install/-uninstall
	// (it must not relaunch itself again).
	EnvDetached = "RHELPER_DETACHED"
)

// NeedsDetach decides whether service-install/-uninstall has to relaunch
// itself outside the agent's exec job: it is in a job (inJob, Windows
// IsProcessInJob), that job is the agent's (EnvExec inherited from the exec
// op) and it is not the relaunched copy already.
func NeedsDetach(inJob bool, getenv func(string) string) bool {
	return inJob && getenv(EnvExec) == "1" && getenv(EnvDetached) == ""
}
