package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
)

func runSSE(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("sse", flag.ContinueOnError)
	flags.SetOutput(stderr)

	timeout := flags.Duration("timeout", 0, "request timeout")
	var headerValues headerValueList
	flags.Var(&headerValues, "header", "request header (repeatable)")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitUsage
		}
		return invalidHTTPRequest(stderr)
	}

	headers, err := buildRequestHeaders(headerValues)
	if err != nil {
		return invalidHTTPRequest(stderr)
	}
	if flags.NArg() != 1 {
		return invalidHTTPRequest(stderr)
	}
	target := flags.Arg(0)
	if *timeout < 0 {
		return invalidHTTPRequest(stderr)
	}

	ctx, cancel := requestContext(*timeout)
	defer cancel()

	request, err := newGuestRequest(ctx, http.MethodGet, target, headers, nil)
	if err != nil {
		return invalidHTTPRequest(stderr)
	}

	response, err := newHTTPClient("").Do(request)
	if err != nil {
		return reportRequestError(stderr, err)
	}
	defer func() { _ = response.Body.Close() }()

	if isFailedStatus(response.StatusCode) {
		_, _ = fmt.Fprintf(stderr, "HTTP status %d\n", response.StatusCode)
		return exitHTTPStatus
	}
	if err := copyResponseBody(stdout, response.Body); err != nil {
		return reportRequestError(stderr, err)
	}
	return exitOK
}
