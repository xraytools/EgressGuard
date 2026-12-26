package main

import (
	"embed"
	"errors"
	"io"
)

//go:embed deploy/egressguard-*.service deploy/egressguard-https-renew.timer
var serviceUnits embed.FS

func printServiceUnit(output io.Writer, args []string) error {
	if len(args) != 1 || (args[0] != "central" && args[0] != "node") {
		return errors.New("usage: egressguard service-unit {central|node}")
	}
	unit, err := serviceUnits.ReadFile("deploy/egressguard-" + args[0] + ".service")
	if err != nil {
		return err
	}
	_, err = output.Write(unit)
	return err
}
