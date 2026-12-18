package tplinkjetstream

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

const (
	replayVLANPath       = "/data/vlanCfg.json"
	replayPortConfigPath = "/data/swtPortCfg.json?tab=unit1"
	replayPortVLANPath   = "/data/vlanPortCfg.json?tab=unit1"
)

type replayFields map[string]json.RawMessage

// The simulator consumes the serialized browser-shaped operation and patches
// the demo envelopes independently of the mutation's expected readback.
func applyReplayRequest(data Responses, request replayRequest) (Responses, error) {
	var body struct {
		Operation string            `json:"operation"`
		New       []replayFields    `json:"new"`
		Keys      []json.RawMessage `json:"key"`
	}
	if err := json.Unmarshal(request.body, &body); err != nil {
		return Responses{}, fmt.Errorf("decode simulated TP-Link request: %w", err)
	}
	var row replayFields
	var key json.RawMessage
	switch body.Operation {
	case "insert", "update":
		if len(body.New) != 1 || len(body.Keys) != 0 || body.New[0] == nil {
			return Responses{}, fmt.Errorf("TP-Link replay requires exactly one new row")
		}
		row = body.New[0]
		key = row["key"]
	case "remove":
		if len(body.Keys) != 1 || len(body.New) != 0 {
			return Responses{}, fmt.Errorf("TP-Link replay requires exactly one removal key")
		}
		key = body.Keys[0]
	default:
		return Responses{}, fmt.Errorf("unrecognized TP-Link replay operation %q", body.Operation)
	}
	var target *[]byte
	switch request.path {
	case replayVLANPath:
		target = &data.VLANs
		if body.Operation == "insert" {
			key = row["vlanid"]
			row["key"] = key
		}
	case replayPortConfigPath:
		target = &data.PortConfig
	case replayPortVLANPath:
		target = &data.PortVLANs
	default:
		return Responses{}, fmt.Errorf("unrecognized TP-Link replay path %q", request.path)
	}
	if request.path != replayVLANPath && body.Operation != "update" {
		return Responses{}, fmt.Errorf("TP-Link replay only updates existing physical ports")
	}
	var err error
	*target, err = rewriteReplayTable(*target, body.Operation, "key", key, row)
	if err != nil {
		return Responses{}, err
	}
	if status, ok := row["status"]; ok && request.path == replayPortConfigPath {
		data.Ports, err = rewriteReplayTable(data.Ports, "update", "port", key, replayFields{"state": status})
		if err != nil {
			return Responses{}, err
		}
	}
	return data, nil
}

func rewriteReplayTable(table []byte, op, keyField string, rawKey json.RawMessage, row replayFields) ([]byte, error) {
	var envelope replayFields
	if err := json.Unmarshal(table, &envelope); err != nil {
		return nil, err
	}
	var rows []replayFields
	if err := json.Unmarshal(envelope["data"], &rows); err != nil {
		return nil, err
	}
	key, err := replayKey(rawKey)
	if err != nil {
		return nil, err
	}
	index := -1
	for i, candidate := range rows {
		candidateKey, err := replayKey(candidate[keyField])
		if err != nil {
			return nil, err
		}
		if candidateKey == key {
			index = i
			break
		}
	}
	if op == "insert" && index >= 0 || op != "insert" && index < 0 {
		return nil, fmt.Errorf("TP-Link replay row existence conflicts with %s", op)
	}
	switch op {
	case "insert":
		rows = append(rows, row)
	case "update":
		maps.Copy(rows[index], row)
	case "remove":
		rows = slices.Delete(rows, index, index+1)
	}
	envelope["data"], err = json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}

func replayKey(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", fmt.Errorf("missing TP-Link replay row key")
	}
	if raw[0] == '"' {
		var key string
		err := json.Unmarshal(raw, &key)
		return "port:" + key, err
	}
	var key int
	err := json.Unmarshal(raw, &key)
	return "vlan:" + strconv.Itoa(key), err
}
