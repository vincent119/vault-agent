package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"vault-agent/internal/syncer/domain"
)

const policyValidateUsage = "Usage: vault-agent policy validate (--file <path> | --dir <path>)"

func writeLineBestEffort(w io.Writer, message string) {
	_, _ = fmt.Fprintln(w, message)
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "policy" || args[1] != "validate" {
		writeLineBestEffort(stderr, policyValidateUsage)
		return 2
	}

	flags := flag.NewFlagSet("policy validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	policyFile := flags.String("file", "", "path to one policy YAML file")
	policyDir := flags.String("dir", "", "path to a directory containing policy YAML files")
	flags.Usage = func() { writeLineBestEffort(stderr, policyValidateUsage) }
	if err := flags.Parse(args[2:]); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			flags.Usage()
		}
		return 2
	}
	if flags.NArg() != 0 || (*policyFile == "") == (*policyDir == "") {
		flags.Usage()
		return 2
	}

	if _, err := domain.LoadPolicy(*policyFile, *policyDir); err != nil {
		writeLineBestEffort(stderr, fmt.Sprintf("policy validation failed: %v", err))
		return 1
	}
	if _, err := fmt.Fprintln(stdout, "policy validation succeeded"); err != nil {
		writeLineBestEffort(stderr, fmt.Sprintf("write policy validation result failed: %v", err))
		return 1
	}
	return 0
}
