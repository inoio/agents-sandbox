package learnapply

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

func projectSecretReadRefusal(subject string, opts ApplyOptions, err error) *refusal {
	state := ""
	if opts.Paths.ProjectConfigDir() == "" {
		state = " (the changed project config awaits your approval)"
	}
	return &refusal{
		note: fmt.Sprintf("%s is not written: the project secrets%s cannot be read: %v", subject, state, err),
		err:  err.Error(),
	}
}

func projectSecretNameRefusal(subject, envVar, projectFile string, opts ApplyOptions) *refusal {
	return &refusal{
		note: fmt.Sprintf(
			"%s is not written: the project's %s defines it, and a per-slug entry would hand it to every "+
				"clone of the remote. To keep it in your user config, %s",
			subject,
			projectFile,
			projectSecretMoveStep(envVar, projectFile, opts),
		),
		err: "",
	}
}

func projectSecretReferenceRefusal(envVar, subject, projectFile string, opts ApplyOptions) *refusal {
	return &refusal{
		note: fmt.Sprintf(
			"%s is not written: it references %s, which the project's %s defines, and it would reach "+
				"every clone of the remote, where the project secret does not. To use it, %s, then change "+
				"the agent config in a new learning session",
			subject,
			envVar,
			projectFile,
			projectSecretMoveStep(envVar, projectFile, opts),
		),
		err: "",
	}
}

func projectSecretMoveStep(envVar, projectFile string, opts ApplyOptions) string {
	moveStep := "move " + envVar + " with `agents-sandbox config harden`"
	if projectFile == configpaths.EnvSecretFileName {
		moveStep = fmt.Sprintf(
			"move %s by hand from the project's %s into %s as a YAML entry",
			envVar,
			configpaths.EnvSecretFileName,
			secretFilePath(opts.Paths.UserSlugConfigDir(opts.Slug)),
		)
	}
	if opts.Paths.ProjectConfigDir() == "" {
		moveStep = "approve the changed project config (`agents-sandbox run` asks for it), then " + moveStep
	}
	return moveStep
}
