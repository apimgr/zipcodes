package app

import (
	"bufio"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"golang.org/x/term"
)

var errConfirmationRequired = errors.New("interactive confirmation is required")

func confirmDestructiveOperation(input io.Reader, output io.Writer, language, promptKey, expected string, skip bool, terminal bool) error {
	if skip {
		return nil
	}
	if !terminal {
		return errConfirmationRequired
	}
	if _, err := fmt.Fprint(output, i18n.T(language, promptKey, map[string]any{"value": expected})); err != nil {
		return err
	}
	value, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && len(value) == 0 {
		return err
	}
	value = strings.TrimSpace(value)
	if subtle.ConstantTimeCompare([]byte(value), []byte(expected)) != 1 {
		return errors.New(i18n.T(language, "cli.destructive_confirmation_mismatch", nil))
	}
	return nil
}

func confirmFromTerminal(language, promptKey, expected string, skip bool) error {
	return confirmDestructiveOperation(os.Stdin, os.Stderr, language, promptKey, expected, skip, term.IsTerminal(int(os.Stdin.Fd())))
}
