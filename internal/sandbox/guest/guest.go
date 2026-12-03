// Package guest holds the identity of the accounts the launcher uses inside the
// project VM.
package guest

// DefaultUser is the unprivileged account the agent and its setup run as.
const DefaultUser = "dev"

// RootUser is the VM root account, used for privileged setup steps.
const RootUser = "root"
