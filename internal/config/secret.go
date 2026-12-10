package config

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrSecretNotFound is returned by a SecretGetter when the parameter is missing.
var ErrSecretNotFound = errors.New("secret parameter not found")

// SecretGetter fetches a decrypted secret by parameter name.
type SecretGetter interface {
	GetSecret(ctx context.Context, name string) (string, error)
}

// secretFetchTimeout bounds the cold-start SSM call.
const secretFetchTimeout = 3 * time.Second

// ResolveSecret returns cfg with WebhookSecret and OriginAuth filled in from
// their SSM parameters when they were not provided directly. Values are never
// logged.
func ResolveSecret(ctx context.Context, cfg Config, g SecretGetter) (Config, error) {
	var err error
	if cfg.WebhookSecret, err = resolveOne(ctx, g, "webhook secret", cfg.WebhookSecret, cfg.WebhookSecretParam); err != nil {
		return cfg, err
	}
	if cfg.OriginAuth, err = resolveOne(ctx, g, "origin auth secret", cfg.OriginAuth, cfg.OriginAuthParam); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func resolveOne(ctx context.Context, g SecretGetter, what, value, param string) (string, error) {
	if value != "" || param == "" {
		return value, nil
	}
	ctx, cancel := context.WithTimeout(ctx, secretFetchTimeout)
	defer cancel()
	v, err := g.GetSecret(ctx, param)
	if err != nil {
		return "", fmt.Errorf("fetch %s %q: %w", what, param, err)
	}
	if len(v) < MinWebhookSecretLen {
		return "", fmt.Errorf("%s %q must be at least %d bytes", what, param, MinWebhookSecretLen)
	}
	return v, nil
}

// ResolveAgentSecrets fills AgentPasswordHash and SessionKey from SSM when they
// were not provided directly. A missing parameter is not an error: the value
// stays empty and the agent routes stay closed until `make agent-password`
// creates it. Any other failure is returned.
func ResolveAgentSecrets(ctx context.Context, cfg Config, g SecretGetter) (Config, error) {
	var err error
	if cfg.AgentPasswordHash, err = resolveOptional(ctx, g, "agent password hash", cfg.AgentPasswordHash, cfg.AgentPasswordHashParam); err != nil {
		return cfg, err
	}
	if cfg.SessionKey, err = resolveOptional(ctx, g, "session key", cfg.SessionKey, cfg.SessionKeyParam); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func resolveOptional(ctx context.Context, g SecretGetter, what, value, param string) (string, error) {
	v, err := resolveOne(ctx, g, what, value, param)
	if errors.Is(err, ErrSecretNotFound) {
		return "", nil
	}
	return v, err
}
