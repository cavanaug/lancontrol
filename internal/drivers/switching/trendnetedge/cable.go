package trendnetedge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const cableResultScript = "/DS/CableDiag.js"

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > d.ports || strconv.Itoa(number) != port {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	lock, err := lockApply(d.mac)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	if err := d.checkIdentity(ctx); err != nil {
		return switches.CableTestResult{}, err
	}
	before, err := d.script(ctx, cableResultScript)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loop, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loopPorts, err := d.loopPorts(loop)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, data, err := d.readPorts(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	trunks, err := d.readTrunks(ctx, data)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	index := number - 1
	blocked := loopPorts[index].Status != "Normal" || ports[index].link != 0
	if err := switches.CheckCableTestPort(ports[index].status(index), "", nil, blocked); err != nil {
		return switches.CableTestResult{}, err
	}
	if err := (writeState{trunks: trunks}).checkPortTrunks([]int{index}); err != nil {
		return switches.CableTestResult{}, err
	}
	return d.runCableTest(ctx, number, before)
}

func (d *device) runCableTest(ctx context.Context, number int, before dataScript) (switches.CableTestResult, error) {
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	uncertain := fmt.Errorf("%w: EdgeSmart did not verify the cable result for port %d", switches.ErrApplyUncertain, number)
	form := url.Values{"testport": {strconv.Itoa(number)}}
	if _, err := d.request(ctx, http.MethodPost, "/cgi/CableDiag.cgi", form); err != nil {
		return switches.CableTestResult{}, uncertain
	}
	resultCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	previous, previousErr := parseCableResult(before, number)
	for {
		after, err := d.script(resultCtx, cableResultScript)
		if err != nil {
			return switches.CableTestResult{}, uncertain
		}
		result, err := parseCableResult(after, number)
		if err == nil && (previousErr != nil || !reflect.DeepEqual(previous, result)) {
			return result, nil
		}
		if switches.WaitCableResult(resultCtx, time.Second) != nil {
			return switches.CableTestResult{}, uncertain
		}
	}
}

func parseCableResult(data dataScript, number int) (switches.CableTestResult, error) {
	port, err := data.number("ds_PortTest", 1, number)
	var pairs [][]*int
	if err != nil || port != number || data.decode("ds_MDIStatus", &pairs) != nil || len(pairs) != 4 {
		return switches.CableTestResult{}, invalidData("cable result port or pair table")
	}
	result := switches.CableTestResult{Port: strconv.Itoa(port), Pairs: make([]switches.CableTestPair, 4)}
	for i, row := range pairs {
		if len(row) != 2 || row[0] == nil || row[1] == nil || *row[1] < -1 {
			return switches.CableTestResult{}, invalidData("cable pair")
		}
		status := map[int]string{0: "normal", 1: "open", 2: "short", 4: "crosstalk", 5: "unavailable"}[*row[0]]
		if status == "" {
			return switches.CableTestResult{}, invalidData("cable pair status")
		}
		pair := switches.CableTestPair{Pair: string(rune('A' + i)), Status: status}
		if status != "normal" && status != "unavailable" && *row[1] > 0 {
			distance := float64(*row[1])
			pair.FaultMeters = &distance
		}
		result.Pairs[i] = pair
	}
	return result, nil
}
