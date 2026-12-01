package main

import (
	"errors"
	"os"
	"strconv"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
)

func verifyArtifact(args []string) error {
	if len(args) != 3 {
		return errors.New("usage: nodecontrold verify-archive LENGTH SHA256 FILE")
	}
	n, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return err
	}
	f, err := os.Open(args[2])
	if err != nil {
		return err
	}
	defer f.Close()
	return artifact.Verify(f, artifact.Manifest{Length: n, SHA256: args[1]})
}
