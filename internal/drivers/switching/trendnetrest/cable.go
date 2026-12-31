package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const cableStartPath = "/api/ports/cablediag_extended/"

func (d *device) cableTestAvailable() bool {
	return d.hasStockLayer2Reads() && d.mac != "" && d.layer2DraftWrites
}

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	if !d.cableTestAvailable() || webmgmt.VerifiedOnly(ctx) {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	index := d.profile.portNumber(port)
	if index < 1 || index > d.profile.physicalPorts-d.profile.fiberPorts {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	lock, err := lockApply(d.mac)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.CableTestResult{}, err
	}
	uplink, err := d.ManagementUplink(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if uplink == "" {
		return switches.CableTestResult{}, fmt.Errorf("%w: TRENDnet management uplink is unknown", switches.ErrConflict)
	}
	lags, err := d.readLiveLAGMembership(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loop, loopPorts, err := d.readLoopDetection(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, err := d.ports(readsnapshot.Bypass(ctx))
	if err != nil {
		return switches.CableTestResult{}, err
	}
	blocked := loop.Enabled && len(loopPorts) == 0 || len(loopPorts) != 0 && loopPorts[index-1].Status != "Normal"
	if err := switches.CheckCableTestPort(ports[index-1].status, uplink, lags, blocked); err != nil {
		return switches.CableTestResult{}, err
	}
	return d.runCableTest(ctx, port)
}

func (d *device) runCableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	if d.token == "" {
		return switches.CableTestResult{}, switches.ErrSessionExpired
	}
	uncertain := fmt.Errorf("%w: TRENDnet did not verify the cable result for port %s", switches.ErrApplyUncertain, port)
	path, err := d.startCableTest(ctx, port)
	if err != nil {
		return switches.CableTestResult{}, uncertain
	}
	resultCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	for {
		data, err := d.request(resultCtx, http.MethodGet, path, d.token, nil, 16<<10)
		if err == nil {
			result, err := parseCableResult(data, port)
			if err != nil {
				return switches.CableTestResult{}, uncertain
			}
			return result, nil
		}
		var status responseStatus
		if !errors.As(err, &status) || status != http.StatusNotFound || switches.WaitCableResult(resultCtx, time.Second) != nil {
			return switches.CableTestResult{}, uncertain
		}
	}
}

func (d *device) startCableTest(ctx context.Context, port string) (string, error) {
	target := d.origin.ResolveReference(&url.URL{Path: cableStartPath + port})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	client := webmgmt.SingleAttempt(d.client)
	defer client.CloseIdleConnections()
	response, err := webmgmt.Do(client, req, "Start cable test")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var ack struct {
		Result struct {
			Code *int   `json:"errCode"`
			File string `json:"fileURL"`
		} `json:"restful_res"`
	}
	if response.StatusCode != http.StatusOK ||
		json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&ack) != nil || ack.Result.Code == nil || *ack.Result.Code != 0 {
		return "", errors.New("invalid TRENDnet cable test acknowledgment")
	}
	return cableResultPath(ack.Result.File)
}

var cableResultFile = regexp.MustCompile(`^/?tmp_result/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func cableResultPath(raw string) (string, error) {
	if !cableResultFile.MatchString(raw) {
		return "", errors.New("invalid TRENDnet cable result location")
	}
	return "/" + strings.TrimPrefix(raw, "/"), nil
}

func parseCableResult(data []byte, port string) (switches.CableTestResult, error) {
	var reply struct {
		Result struct {
			Code  *int `json:"errCode"`
			Pairs map[string]struct {
				Status string   `json:"status"`
				Length *float64 `json:"length"`
			} `json:"CableDiagResult"`
		} `json:"restful_res"`
	}
	invalid := errors.New("invalid TRENDnet cable result")
	if json.Unmarshal(data, &reply) != nil || reply.Result.Code == nil || *reply.Result.Code != 0 || len(reply.Result.Pairs) != 4 {
		return switches.CableTestResult{}, invalid
	}
	result := switches.CableTestResult{Port: port, Pairs: make([]switches.CableTestPair, 0, 4)}
	for _, name := range []string{"A", "B", "C", "D"} {
		raw := reply.Result.Pairs["pair"+name]
		status := map[string]string{
			"OK": "normal", "OPEN": "open", "SHORT": "short", "OPEN SHORT": "open_short",
			"CROSSTALK": "crosstalk", "UNKNOWN": "unknown",
		}[strings.ToUpper(raw.Status)]
		if status == "" || raw.Length == nil || *raw.Length < -1 {
			return switches.CableTestResult{}, invalid
		}
		pair := switches.CableTestPair{Pair: name, Status: status}
		if *raw.Length >= 0 {
			switch status {
			case "normal":
				pair.LengthMeters = raw.Length
			case "open", "short", "open_short", "crosstalk":
				pair.FaultMeters = raw.Length
			}
		}
		result.Pairs = append(result.Pairs, pair)
	}
	return result, nil
}
