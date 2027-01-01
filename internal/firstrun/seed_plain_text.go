package firstrun

import (
	"fmt"

	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// PlainTextLeftOutHint tells where a setting left out because its value
// collides with a credential can be configured by hand: in the per-slug agent
// config, with the secret in env.secret.yaml and a placeholder in the config.
func PlainTextLeftOutHint(configDir string) string {
	return fmt.Sprintf("Left out settings whose value collides with a secret stay on your host; to use them, "+
		"add them to your config in the per-slug agent config at `%s`, declare their secret in `env.secret.yaml`, "+
		"and reference it there by a `${NAME}` placeholder instead of writing the key into the config.", configDir)
}

// plainTextLeftOutHintOf is PlainTextLeftOutHint for a declined collision.
func plainTextLeftOutHintOf(decl declarations, configDir string) string {
	if !decl.plainTextDeclined {
		return ""
	}
	return PlainTextLeftOutHint(configDir)
}

// plainTextCollisionRefusal is the non-interactive refusal of the first
// colliding occurrence, naming the setting and the credential's source without
// the value.
func plainTextCollisionRefusal(agentName string, collision transfer.ImportPlainTextCollision) string {
	if len(collision.Occurrences) == 0 {
		return ""
	}
	first := collision.Occurrences[0]
	return transfer.Render(first.Occurrence.File, agentName, transfer.TransferSeed, []transfer.TransferRefusal{{
		Reason:   transfer.ReasonExcludedPath,
		Location: first.Location,
		// gomutants:disable-next-line INVERT_NEGATIVES,INTEGER_DECREMENT,INTEGER_INCREMENT reason="Render never reads the offset of a collision refusal, so every offset renders identically"
		Offset:  -1,
		Meaning: "",
		Collision: &transfer.Collision{
			Member:     first.Occurrence.Member,
			SourceFile: first.SourceFile,
			SourcePath: first.SourcePath,
		},
		Lacks: nil,
	}})
}

// approveEveryPlainTextCollision accepts every plain-text collision, as the dry
// run accepts every later offer.
func approveEveryPlainTextCollision(offer SummaryOffer) SummaryAnswer {
	answer := takeEverySetting(offer)
	for _, collision := range offer.Review(answer.LeftOut, nil).PlainTextCollisions {
		for _, occurrence := range collision.Occurrences {
			answer.PlainTextApprovals = append(answer.PlainTextApprovals, occurrence.Occurrence)
		}
	}
	return answer
}
