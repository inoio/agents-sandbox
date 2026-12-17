package main

import (
	"github.com/inoio/agents-sandbox/internal/runoptions"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
)

const (
	pFlagYes      = "yes"
	pFlagLogLevel = "log-level"
	pFlagQuiet    = "quiet"

	cmdRun        = "run"
	cmdShell      = "shell"
	cmdDoctor     = "doctor"
	cmdBuild      = "build"
	cmdDockerfile = "dockerfile"
	cmdList       = "list"
	cmdTree       = "tree"
	cmdVersion    = "version"
	cmdHelp       = "help"
	cmdCompletion = "completion"
	cmdConfig     = "config"
	cmdUpgrade    = "upgrade"
	cmdAgent      = "agent"
	cmdHome       = "home"
	cmdPaths      = "paths"
	cmdImage      = "image"
	cmdVolume     = "volume"
	cmdSandbox    = "sandbox"
	cmdStorage    = "storage"
	cmdDF         = "df"
	cmdPrune      = "prune"
	cmdStop       = "stop"
	cmdKill       = "kill"
	cmdMigrate    = "migrate"
	cmdReset      = "reset"
	cmdEdit       = "edit"
	cmdRemove     = "remove"
	cmdInspect    = "inspect"
	cmdCopy       = "copy"
	cmdCompact    = "compact"
	cmdState      = "state"
	cmdRepair     = "repair"
	cmdLearn      = "learn"
	cmdHarden     = "harden"
	cmdProvision  = "provision"

	flagRemove = "rm"

	flagRebuild        = runoptions.FlagRebuild
	flagNoRebuild      = runoptions.FlagNoRebuild
	flagCpus           = "cpus"
	flagMemory         = "memory"
	flagTmpSize        = "tmp-size"
	flagDiskSize       = "disk-size"
	flagWorkspaceQuota = "workspace-quota"
	// The readiness-timeout flags share their names with the config keys so
	// bindConfigFlags binds them (see internal/viperconfig's registry).
	flagDockerReadyTimeout = "docker-ready-timeout"
	flagDaemonReadyTimeout = "daemon-ready-timeout"
	flagDryRun             = runoptions.FlagDryRun
	flagDryRunShort        = "n"
	flagDryRunVM           = runoptions.FlagDryRunVM
	flagForce              = "force"
	flagPurge              = "purge"
	flagOlderThan          = "older-than"
	flagWorktree           = runoptions.FlagWorktree
	flagRoot               = runoptions.FlagRoot
	flagServeOnly          = runoptions.FlagServeOnly
	flagLearn              = runoptions.FlagLearn
	flagNetwork            = runoptions.FlagNetwork
	flagDNSServers         = runoptions.FlagDNSServers
	flagProxy              = runoptions.FlagProxy
	flagPort               = runoptions.FlagPort
	flagAgent              = runoptions.FlagAgent
	flagNotify             = runoptions.FlagNotify
	flagOpenLinks          = runoptions.FlagOpenLinks
	flagNestedVirt         = runoptions.FlagNestedVirt
	flagDocker             = "docker"
	flagDockerCompose      = "docker-compose"
	flagAgentVersion       = "agent-version"
	flagChannel            = "channel"
	flagLabel              = "label"
	flagIncludeTasks       = "include-tasks"
	flagLimit              = "limit"
	flagRunning            = "running"
	flagStopped            = "stopped"
	flagFormat             = "format"
	flagVerbose            = "verbose"
	flagDisk               = "disk"
	flagRootOnly           = "root-only"
	flagLayers             = "layers"
	flagTarget             = "target"

	annotationAlsoAs = naming.Prefix + "/also-as"
	annotationArgs   = naming.Prefix + "/args"
)

var (
	cmdListAliases    = []string{"ls"}
	cmdShellAliases   = []string{"sh"}
	cmdConfigAliases  = []string{"cfg"}
	cmdImageAliases   = []string{"img"}
	cmdVolumeAliases  = []string{"vol"}
	cmdSandboxAliases = []string{"sb"}
	cmdRemoveAliases  = []string{"rm"}
	cmdCopyAliases    = []string{"cp"}
)

// namedArg represents a named positional argument for display in usage and tree output.
type namedArg struct {
	Name string `json:"name"`
	Help string `json:"help"`
}
