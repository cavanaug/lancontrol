package inventory

import (
	"context"
	"errors"
	"fmt"
)

func decodeSecretProviders(raw map[any]secretProvider, field string) (map[string]secretProvider, error) {
	profiles := make(map[string]secretProvider, len(raw))
	for key, provider := range raw {
		name, ok := key.(string)
		if !ok || !aliasName.MatchString(name) {
			return nil, fmt.Errorf("%w: invalid name in %s", errConfig, field)
		}
		if err := validateSecretProvider(provider); err != nil {
			return nil, fmt.Errorf("%w: provider in %s: %v", errConfig, field, err)
		}
		profiles[name] = provider
	}
	return profiles, nil
}

// BackupKey resolves one backup key from the local client configuration.
// An explicit alias takes precedence over the backup_key role. With neither,
// a secret is never implicitly selected, even if it is the only alias.
func BackupKey(ctx context.Context, profile string) (string, error) {
	config, err := loadClientConfig(true)
	if err != nil {
		return "", err
	}
	if config.Secrets != nil {
		if profile == "" {
			profile = config.BackupKeyAlias
		}
		if profile == "" {
			return "", nil
		}
		return resolveBackupKey(ctx, config.configDir, profile, config.Secrets)
	}
	if profile == "" {
		profile = config.BackupKeyProfile
	}
	if profile == "" {
		switch len(config.BackupKeys) {
		case 0:
			return "", nil
		case 1:
			for name := range config.BackupKeys {
				profile = name
			}
		default:
			return "", errors.New("multiple lancontrol backup key profiles; set backup_key_profile or select a profile")
		}
	}
	return resolveBackupKey(ctx, config.configDir, profile, config.BackupKeys)
}

func resolveBackupKey(ctx context.Context, configDir, alias string, keys map[string]secretProvider) (string, error) {
	provider, ok := keys[alias]
	if !ok {
		return "", errors.New("unknown lancontrol backup key alias")
	}
	key, err := resolveSecret(ctx, configDir, alias, provider)
	if err != nil || key == "" {
		return "", errors.New("could not resolve the lancontrol backup key from its configured provider")
	}
	return key, nil
}
