package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const cableTestCommand = "test l1 cable base-t interfaces"

func cableTestAPIRoute() apiRoute {
	return apiRoute{
		apiOperation: apiOperation{
			Method: "POST", Path: "/interfaces/{id}/cable-test", ID: "testInterfaceCable",
			ReadSchema: "cable_test_result", IDType: "string", ApplyOnly: true,
		},
		read: func(client *switchclient.Client, ctx context.Context, port string) (any, error) {
			result, err := client.CableTest(ctx, port)
			if errors.Is(err, switches.ErrApplyUncertain) {
				return nil, &apiFailure{Code: "apply_uncertain", Outcome: "unknown",
					Message: "The switch may have started the cable test. The result could not be verified."}
			}
			return result, err
		},
	}
}

func cableTestPort(words []string) string {
	if len(words) == 4 && strings.EqualFold(strings.Join(words[:3], " "), "test cable interface") {
		return words[3]
	}
	if len(words) != 6 && len(words) != 7 || !strings.EqualFold(strings.Join(words[:5], " "), cableTestCommand) {
		return ""
	}
	if len(words) == 6 || strings.EqualFold(words[5], "ethernet") {
		return words[len(words)-1]
	}
	return ""
}

func (c *console) handleCableTest(ctx context.Context, words []string) (bool, error) {
	apply := words[len(words)-1] == "--apply"
	if apply {
		words = words[:len(words)-1]
	}
	port := cableTestPort(words)
	if port == "" {
		return false, nil
	}
	if c.configuring || c.pending() {
		return true, errors.New("leave configuration mode before starting a cable test")
	}
	if !apply {
		return true, fmt.Errorf("%s requires --apply", cableTestCommand)
	}
	return true, c.executeCableTest(ctx, port)
}

func (c *console) executeCableTest(ctx context.Context, port string) error {
	if err := shellio.CheckApply(ctx); err != nil {
		return err
	}
	if c.device.CableTest == nil {
		return c.unsupported(cableTestCommand)
	}
	result, err := c.device.CableTest.CableTest(ctx, port)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(c.out, "Cable test on %s\n", result.Port); err != nil {
		return err
	}
	if result.Status != "" {
		if _, err := fmt.Fprintf(c.out, "  Status: %s\n", result.Status); err != nil {
			return err
		}
	}
	for _, measurement := range []struct {
		name  string
		value *float64
	}{
		{name: "Length", value: result.LengthMeters},
		{name: "Fault distance", value: result.FaultMeters},
	} {
		if measurement.value != nil {
			if _, err := fmt.Fprintf(c.out, "  %s: %g m\n", measurement.name, *measurement.value); err != nil {
				return err
			}
		}
	}
	if result.LengthRangeMeters != nil {
		if _, err := fmt.Fprintf(c.out, "  Length: %g–%g m\n", result.LengthRangeMeters.Min, result.LengthRangeMeters.Max); err != nil {
			return err
		}
	}
	if result.FaultRangeMeters != nil {
		if _, err := fmt.Fprintf(c.out, "  Fault distance: %g–%g m\n", result.FaultRangeMeters.Min, result.FaultRangeMeters.Max); err != nil {
			return err
		}
	}
	for _, pair := range result.Pairs {
		line := fmt.Sprintf("  Pair %s: %s", pair.Pair, pair.Status)
		if pair.LengthMeters != nil {
			line += fmt.Sprintf(", length %g m", *pair.LengthMeters)
		}
		if pair.FaultMeters != nil {
			line += fmt.Sprintf(", fault distance %g m", *pair.FaultMeters)
		}
		if _, err := fmt.Fprintln(c.out, line); err != nil {
			return err
		}
	}
	return nil
}
