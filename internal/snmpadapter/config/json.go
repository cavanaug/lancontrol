package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

var jsonFieldPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func decodeConfig(data []byte) (fileConfig, error) {
	if !utf8.Valid(data) {
		return fileConfig{}, errors.New("config JSON must be UTF-8")
	}
	// Check the spelling and uniqueness of keys before decoding into structs;
	// encoding/json matches struct fields case-insensitively and accepts duplicates.
	tokens := json.NewDecoder(bytes.NewReader(data))
	tokens.UseNumber()
	if err := checkJSONValue(tokens, 0); err != nil {
		return fileConfig{}, err
	}
	if _, err := tokens.Token(); err != io.EOF {
		return fileConfig{}, fmt.Errorf("config must contain exactly one JSON object (trailing data at byte %d)", tokens.InputOffset())
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var raw fileConfig
	if err := decoder.Decode(&raw); err != nil {
		// Diagnostics must not echo input. Even an unknown field name may be
		// an accidentally pasted credential.
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &typeErr) && typeErr.Field != "":
			return fileConfig{}, fmt.Errorf("config field %s has the wrong JSON type at byte %d", typeErr.Field, typeErr.Offset)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			return fileConfig{}, errors.New("config contains an unknown field; use the documented JSON schema")
		default:
			return fileConfig{}, errors.New("config must be a JSON object matching the documented schema")
		}
	}
	return raw, nil
}

func checkJSONValue(tokens *json.Decoder, depth int) error {
	if depth > 16 {
		return fmt.Errorf("config JSON is too deeply nested at byte %d", tokens.InputOffset())
	}
	token, err := tokens.Token()
	if err != nil {
		return fmt.Errorf("invalid config JSON near byte %d", tokens.InputOffset())
	}
	switch token {
	case nil:
		return fmt.Errorf("config JSON does not allow null values at byte %d", tokens.InputOffset())
	case json.Delim('{'):
		keys := make(map[string]struct{})
		for tokens.More() {
			keyToken, err := tokens.Token()
			key, ok := keyToken.(string)
			if err != nil || !ok || !jsonFieldPattern.MatchString(key) {
				return fmt.Errorf("config JSON requires lowercase snake_case field names near byte %d", tokens.InputOffset())
			}
			if _, exists := keys[key]; exists {
				return fmt.Errorf("config JSON contains a duplicate field at byte %d", tokens.InputOffset())
			}
			keys[key] = struct{}{}
			if err := checkJSONValue(tokens, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for tokens.More() {
			if err := checkJSONValue(tokens, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	if _, err := tokens.Token(); err != nil {
		return fmt.Errorf("invalid config JSON near byte %d", tokens.InputOffset())
	}
	return nil
}
