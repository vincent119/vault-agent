package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"vault-agent/internal/syncer/domain"
)

const policyValidateUsage = "Usage: vault-agent policy validate (--file <path> | --dir <path>)"

func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "policy" || args[1] != "validate" {
		fmt.Fprintln(stderr, policyValidateUsage)
		return 2
	}

	flags := flag.NewFlagSet("policy validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	policyFile := flags.String("file", "", "path to one policy YAML file")
	policyDir := flags.String("dir", "", "path to a directory containing policy YAML files")
	flags.Usage = func() { fmt.Fprintln(stderr, policyValidateUsage) }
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
		fmt.Fprintf(stderr, "policy validation failed: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "policy validation succeeded")
	return 0
}
