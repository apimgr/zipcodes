package main

import (
	"errors"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

type cliExitError struct {
	code int
	err  error
}

func (err *cliExitError) Error() string { return err.err.Error() }

func (err *cliExitError) Unwrap() error { return err.err }

func withCLIExitCode(code int, err error) error {
	if err == nil {
		return nil
	}
	var coded *cliExitError
	if errors.As(err, &coded) {
		return err
	}
	return &cliExitError{code: code, err: err}
}

func cliExitCode(err error) int {
	var coded *cliExitError
	if errors.As(err, &coded) && coded.code != 0 {
		return coded.code
	}
	return 1
}

func cliHTTPError(status int, message string, languages ...string) error {
	if message == "" {
		language := "en"
		if len(languages) > 0 {
			language = languages[0]
		}
		message = i18n.T(language, "client.messages.server_http_status", map[string]any{"status": status})
	}
	code := 1
	switch status {
	case 400, 422:
		code = 65
	case 401, 403:
		code = 77
	case 404:
		code = 66
	default:
		if status >= 500 {
			code = 69
		}
	}
	return withCLIExitCode(code, errors.New(message))
}
