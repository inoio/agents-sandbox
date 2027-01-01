package termio

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
)

func (p *printer) getStdinReader() *bufio.Reader {
	if p.stdinReader == nil {
		p.stdinReader = bufio.NewReader(p.stdin)
	}
	return p.stdinReader
}

func (p *printer) HasTerminal() bool {
	if p.stdin == nil {
		return p.isTerminal(int(os.Stdin.Fd()))
	}
	return p.isTerminal(0)
}

// IsInteractive gates prompts: the stdin TTY check, cleared by --yes, which
// answers a prompt without one. Code that needs the operator's terminal itself
// asks HasTerminal, because --yes clears this but not the terminal.
func (p *printer) IsInteractive() bool {
	return p.HasTerminal() && !p.assumeYes
}

const maxRetries = 5

var errTooManyInvalidInputs = errors.New("too many invalid inputs")

func (p *printer) Select(prompt string, choices []Choice, defaultKey string) (string, error) {
	if !p.IsInteractive() {
		p.Infof("%s: using default '%s'", prompt, defaultKey)
		return defaultKey, nil
	}

	fmt.Fprintf(p.stderr, "%s\n", prompt)
	for _, c := range choices {
		desc := c.Description
		if desc == "" {
			desc = "-"
		}
		marker := ""
		if c.Key == defaultKey {
			marker = " (default)"
		}
		fmt.Fprintf(p.stderr, "  %s) %s%s - %s\n", c.Key, c.Label, marker, desc)
	}
	if defaultKey != "" {
		p.Infof("  default [%s]", defaultKey)
	}

	keys := make(map[string]string, len(choices))
	choiceKeys := make([]string, 0, len(choices))
	for _, c := range choices {
		keys[strings.ToLower(c.Key)] = c.Key
		choiceKeys = append(choiceKeys, c.Key)
	}

	reader := p.getStdinReader()
	for range maxRetries {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimSpace(line)
		if line == "" && defaultKey != "" {
			return defaultKey, nil
		}
		if key, ok := keys[strings.ToLower(line)]; ok {
			return key, nil
		}
		// An empty line with no default is the pressing of Enter, not a wrong
		// answer: say that a choice is needed and name the choices.
		if line == "" && defaultKey == "" && len(choiceKeys) > 0 {
			fmt.Fprintf(p.stderr, "no default: enter one of %s: ", strings.Join(choiceKeys, ", "))
		} else {
			fmt.Fprintf(p.stderr, "invalid input '%s', please try again: ", line)
		}
	}

	return "", errTooManyInvalidInputs
}

func (p *printer) Confirm(prompt string, defaultYes bool) (bool, error) {
	if p.assumeYes {
		return true, nil
	}
	if !p.IsInteractive() {
		return false, ErrConfirmationRequired
	}

	suffix := "y/N"
	if defaultYes {
		suffix = "Y/n"
	}
	fmt.Fprintf(p.stderr, "%s [%s]: ", prompt, suffix)

	line, err := p.getStdinReader().ReadString('\n')
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	case "":
		return defaultYes, nil
	default:
		return false, nil
	}
}

func (p *printer) Input(prompt, defaultValue string) (string, error) {
	if !p.IsInteractive() {
		p.Infof("%s: using default '%s'", prompt, defaultValue)
		return defaultValue, nil
	}

	fmt.Fprintf(p.stderr, "%s [%s]: ", prompt, defaultValue)

	reader := p.getStdinReader()
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return defaultValue, nil
	}
	return line, nil
}
