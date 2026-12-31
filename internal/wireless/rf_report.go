package wireless

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

// RFReport combines independent RF reads. An omitted section was unavailable;
// a present empty array means the read succeeded without observations.
type RFReport struct {
	Device      Device    `json:"device"`
	Radios      []Radio   `json:"radios"`
	Survey      *[]Survey `json:"survey,omitempty"`
	Neighbors   *Scan     `json:"neighbors,omitempty"`
	Clients     *[]Client `json:"clients,omitempty"`
	Unavailable []string  `json:"unavailable,omitempty"`
}

// ReadRFReport reads existing telemetry. It never triggers a scan.
func ReadRFReport(ctx context.Context, backend Backend, caps Capabilities) (RFReport, error) {
	ctx = readsnapshot.Ensure(ctx)
	radioReader, ok := backend.(RadioReader)
	if !ok || !caps.Radios {
		return RFReport{}, Unsupported("RF reports require radio inventory")
	}
	device, err := backend.Device(ctx)
	if err != nil {
		return RFReport{}, err
	}
	radios, err := radioReader.Radios(ctx)
	if err != nil {
		return RFReport{}, err
	}
	report := RFReport{Device: device, Radios: radios}
	if report.Radios == nil {
		report.Radios = []Radio{}
	}
	if reader, ok := backend.(SurveyReader); ok && caps.Survey {
		if rows, err := reader.Survey(ctx); err != nil {
			report.Unavailable = append(report.Unavailable, "survey")
		} else {
			if rows == nil {
				rows = []Survey{}
			}
			report.Survey = &rows
		}
	}
	if reader, ok := backend.(NeighborReader); ok && caps.Neighbors {
		if scan, err := reader.Neighbors(ctx); err != nil {
			report.Unavailable = append(report.Unavailable, "neighbors")
		} else {
			if scan.Neighbors == nil {
				scan.Neighbors = []Neighbor{}
			}
			report.Neighbors = &scan
		}
	}
	if reader, ok := backend.(ClientReader); ok && caps.Clients {
		if rows, err := reader.Clients(ctx); err != nil {
			report.Unavailable = append(report.Unavailable, "clients")
		} else {
			if rows == nil {
				rows = []Client{}
			}
			report.Clients = &rows
		}
	}
	if err := ctx.Err(); err != nil {
		return RFReport{}, err
	}
	return report, nil
}
