// Package detached runs the launcher's services as runtime-owned detached jobs.
// It owns the launch/readiness recipe (marker identity, stale-instance kill,
// health-probe readiness) and its two adapters: the rootless Docker engine and
// the agent serve daemon.
package detached
