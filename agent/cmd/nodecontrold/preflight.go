package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func preflight(command string) error {
	const limit = 1 << 20
	reader := &io.LimitedReader{R: os.Stdin, N: limit + 1}
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	var req migration.Request
	var evac migration.Evacuation
	var input any = &req
	if command == "evacuation-plan" {
		input = &evac
	}
	if err := dec.Decode(input); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF || reader.N == 0 {
		return errors.New("expected one bounded preflight request")
	}
	if command == "evacuation-plan" {
		rows, err := migration.PlanEvacuation(evac)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	result := migration.Evaluate(req)
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	if !result.Eligible {
		return errors.New("preflight declined")
	}
	return nil
}
