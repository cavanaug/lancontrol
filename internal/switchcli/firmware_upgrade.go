package switchcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func firmwareRoute(path, id, action, schema string) apiRoute {
	return apiRoute{apiOperation: apiOperation{
		Method: "POST", Path: path, ID: id, Action: action, BodyRequired: true,
		RequestSchema: schema, ReadSchema: "firmware_upgrade_result", ApplyOnly: action != "prepare",
	}}
}

func executeFirmwareAPI(ctx context.Context, action string, options apiOptions, in io.Reader) (any, error) {
	data, err := readAPIData(options, in)
	if err != nil {
		return nil, err
	}
	fields := []string{"directory"}
	if action != "deploy" {
		fields = append(fields, "keep_settings")
	}
	if action == "prepare" {
		fields = append(fields, "image", "latest")
	}
	received, err := apiObject(data, fields...)
	if err != nil {
		return nil, err
	}
	var request switchclient.FirmwarePrepareRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, invalidAPI("invalid firmware request field types")
	}
	if request.Latest && received["image"] != nil {
		return nil, invalidAPI("provide an image or request the latest firmware")
	}
	if action == "upgrade" {
		request.Latest = true
	}
	result, err := runFirmwareUpgrade(ctx, action, options.config, request)
	switch {
	case errors.Is(err, switches.ErrApplyUncertain):
		return nil, &apiFailure{Code: "apply_uncertain", Outcome: "unknown", Message: err.Error()}
	case errors.Is(err, switches.ErrInvalidRequest):
		return nil, invalidAPI(err.Error())
	case errors.Is(err, switches.ErrConflict):
		return nil, &apiFailure{Code: "conflict", Message: err.Error()}
	default:
		return result, err
	}
}

func runFirmwareUpgrade(ctx context.Context, action string, config switchclient.Config, request switchclient.FirmwarePrepareRequest) (switches.FirmwareUpgradeResult, error) {
	if strings.TrimSpace(config.Host) == "" || strings.TrimSpace(request.Directory) == "" {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("%w: host and local firmware directory are required", switches.ErrInvalidRequest)
	}
	if action != "deploy" {
		if err := request.Validate(); err != nil {
			return switches.FirmwareUpgradeResult{}, err
		}
	}
	config, err := apiCredentials(ctx, config)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	service, closeSession, err := switchclient.OpenFirmwareUpgrade(ctx, config)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer closeSession()
	if action != "deploy" {
		result, err := switchclient.PrepareFirmware(ctx, service, request)
		if err != nil || action == "prepare" || result.Status == "up_to_date" {
			return result, err
		}
	}
	return switchclient.DeployFirmware(ctx, service, request.Directory)
}
