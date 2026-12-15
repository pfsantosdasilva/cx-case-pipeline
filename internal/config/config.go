// Package config loads service configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var modelIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{3,200}$`)

var busNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,256}$`)

var tableNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`)

// Config holds the runtime settings of the API.
type Config struct {
	HTTPAddr         string
	Region           string
	DynamoDBEndpoint string // empty means the real AWS endpoint
	SQSEndpoint      string // empty means the real AWS endpoint
	SQSQueueName     string
	// EventsQueueName is the inbound event queue; only the local poller and
	// the emit tool read it (on Lambda the event source mapping delivers).
	EventsQueueName string
	CasesTable      string
	// EventBusName is the cx-bus event bus. BusOutQueueName is the local
	// stand-in: used instead of the bus whenever SQSEndpoint is set.
	EventBusName    string
	BusOutQueueName string
	// WebhookSecret signs inbound webhooks. When empty, WebhookSecretParam
	// names the SSM parameter that holds it (see ResolveSecret).
	WebhookSecret      string
	WebhookSecretParam string
	// OriginAuth is the shared secret Cloudflare sends in X-Origin-Auth.
	// When empty, OriginAuthParam names the SSM parameter that holds it.
	OriginAuth      string
	OriginAuthParam string
	// Agent login. Hash and key come from the environment or, when empty, the
	// SSM parameters named by the *Param fields. Missing values leave the
	// agent routes closed (see ResolveAgentSecrets).
	AgentUsername          string
	AgentPasswordHash      string
	AgentPasswordHashParam string
	SessionKey             string
	SessionKeyParam        string
	// AgentInsecureCookie drops the Secure cookie flag; local http only.
	AgentInsecureCookie bool
	// FormRateLimit submissions are allowed per visitor per FormRateWindow.
	FormRateLimit  int
	FormRateWindow time.Duration
	// FormDailyCap is the global cap on cases created through the form per UTC day.
	FormDailyCap int
	// LoginRateLimit attempts are allowed per visitor per LoginRateWindow.
	LoginRateLimit  int
	LoginRateWindow time.Duration

	// Worker only: classifier provider and daily denial-of-wallet caps.
	LLMProvider         string // "fake" | "bedrock"
	BedrockModelID      string
	LLMDailyLimit       int
	LLMSourceDailyLimit int
}

// MinWebhookSecretLen is the minimum length of WEBHOOK_SECRET and ORIGIN_AUTH in bytes.
const MinWebhookSecretLen = 32

// Load reads the configuration using getenv (usually os.Getenv), applies
// defaults and validates the result.
func Load(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	limit, err := strconv.Atoi(get("FORM_RATE_LIMIT", "5"))
	if err != nil || limit < 1 {
		errs = append(errs, errors.New("FORM_RATE_LIMIT must be an integer >= 1"))
	}
	window, err := time.ParseDuration(get("FORM_RATE_WINDOW", "10m"))
	if err != nil || window < time.Second {
		errs = append(errs, errors.New("FORM_RATE_WINDOW must be a duration >= 1s, e.g. 10m"))
	}
	dailyCap, err := strconv.Atoi(get("FORM_DAILY_CAP", "200"))
	if err != nil || dailyCap < 1 {
		errs = append(errs, errors.New("FORM_DAILY_CAP must be an integer >= 1"))
	}
	loginLimit, err := strconv.Atoi(get("LOGIN_RATE_LIMIT", "5"))
	if err != nil || loginLimit < 1 {
		errs = append(errs, errors.New("LOGIN_RATE_LIMIT must be an integer >= 1"))
	}
	loginWindow, err := time.ParseDuration(get("LOGIN_RATE_WINDOW", "1m"))
	if err != nil || loginWindow < time.Second {
		errs = append(errs, errors.New("LOGIN_RATE_WINDOW must be a duration >= 1s, e.g. 1m"))
	}
	c := Config{
		HTTPAddr:         get("HTTP_ADDR", ":8080"),
		Region:           get("AWS_REGION", "us-east-1"),
		DynamoDBEndpoint: get("DYNAMODB_ENDPOINT", ""),
		SQSEndpoint:      get("SQS_ENDPOINT", ""),
		SQSQueueName:     get("SQS_QUEUE_NAME", "cases"),
		CasesTable:       get("CASES_TABLE", "cx-cases"),
		EventBusName:     get("EVENT_BUS_NAME", "cx-bus"),
		BusOutQueueName:  get("BUS_OUT_QUEUE_NAME", "bus-out"),
		WebhookSecret:    get("WEBHOOK_SECRET", ""),

		WebhookSecretParam: get("WEBHOOK_SECRET_PARAM", ""),
		OriginAuth:         get("ORIGIN_AUTH", ""),
		OriginAuthParam:    get("ORIGIN_AUTH_PARAM", ""),
		FormRateLimit:      limit,
		FormRateWindow:     window,
		FormDailyCap:       dailyCap,
		LoginRateLimit:     loginLimit,
		LoginRateWindow:    loginWindow,

		AgentUsername:          get("AGENT_USERNAME", "agent"),
		AgentPasswordHash:      get("AGENT_PASSWORD_HASH", ""),
		AgentPasswordHashParam: get("AGENT_PASSWORD_HASH_PARAM", ""),
		SessionKey:             get("SESSION_KEY", ""),
		SessionKeyParam:        get("SESSION_KEY_PARAM", ""),
		AgentInsecureCookie:    get("AGENT_INSECURE_COOKIE", "") == "1",
	}
	if c.SessionKey != "" && len(c.SessionKey) < MinWebhookSecretLen {
		errs = append(errs, fmt.Errorf("SESSION_KEY must be at least %d bytes", MinWebhookSecretLen))
	}
	return c, errors.Join(append(errs, c.validate(), c.validateSecret(), c.validateOrigin())...)
}

// LoadWorker reads the settings the worker needs (region, endpoints, queue
// and table). It does not need the webhook secret or the form rate limit.
func LoadWorker(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	positive := func(key, def string) int {
		n, err := strconv.Atoi(get(key, def))
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s must be an integer >= 1", key))
		}
		return n
	}
	c := Config{
		LLMProvider:         get("LLM_PROVIDER", "fake"),
		BedrockModelID:      get("BEDROCK_MODEL_ID", "amazon.nova-micro-v1:0"),
		LLMDailyLimit:       positive("LLM_DAILY_LIMIT", "200"),
		LLMSourceDailyLimit: positive("LLM_SOURCE_DAILY_LIMIT", "100"),
		HTTPAddr:            ":8080",
		Region:              get("AWS_REGION", "us-east-1"),
		DynamoDBEndpoint:    get("DYNAMODB_ENDPOINT", ""),
		SQSEndpoint:         get("SQS_ENDPOINT", ""),
		SQSQueueName:        get("SQS_QUEUE_NAME", "cases"),
		CasesTable:          get("CASES_TABLE", "cx-cases"),
		EventBusName:        get("EVENT_BUS_NAME", "cx-bus"),
		BusOutQueueName:     get("BUS_OUT_QUEUE_NAME", "bus-out"),
	}
	if c.LLMProvider != "fake" && c.LLMProvider != "bedrock" {
		errs = append(errs, fmt.Errorf("LLM_PROVIDER %q must be fake or bedrock", c.LLMProvider))
	}
	if !modelIDRe.MatchString(c.BedrockModelID) {
		errs = append(errs, fmt.Errorf("BEDROCK_MODEL_ID %q is invalid", c.BedrockModelID))
	}
	return c, errors.Join(append(errs, c.validate())...)
}

// LoadEvents reads the settings of the events consumer: region, endpoints,
// the cases queue it feeds, the table, and the local events queue name.
func LoadEvents(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	c := Config{
		HTTPAddr:         ":8080",
		Region:           get("AWS_REGION", "us-east-1"),
		DynamoDBEndpoint: get("DYNAMODB_ENDPOINT", ""),
		SQSEndpoint:      get("SQS_ENDPOINT", ""),
		SQSQueueName:     get("SQS_QUEUE_NAME", "cases"),
		EventsQueueName:  get("EVENTS_QUEUE_NAME", "events"),
		EventBusName:     get("EVENT_BUS_NAME", "cx-bus"),
		BusOutQueueName:  get("BUS_OUT_QUEUE_NAME", "bus-out"),
		CasesTable:       get("CASES_TABLE", "cx-cases"),
	}
	var errs []error
	if strings.ContainsAny(c.EventsQueueName, " /") {
		errs = append(errs, fmt.Errorf("EVENTS_QUEUE_NAME %q is invalid", c.EventsQueueName))
	}
	return c, errors.Join(append(errs, c.validate())...)
}

// LoadSweeper reads the settings of the outbox sweeper: region, endpoints,
// table and bus name (and the local bus-out queue stand-in).
func LoadSweeper(getenv func(string) string) (Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	c := Config{
		HTTPAddr:         ":8080",
		Region:           get("AWS_REGION", "us-east-1"),
		DynamoDBEndpoint: get("DYNAMODB_ENDPOINT", ""),
		SQSEndpoint:      get("SQS_ENDPOINT", ""),
		EventBusName:     get("EVENT_BUS_NAME", "cx-bus"),
		BusOutQueueName:  get("BUS_OUT_QUEUE_NAME", "bus-out"),
		CasesTable:       get("CASES_TABLE", "cx-cases"),
	}
	return c, c.validate()
}

func (c Config) validate() error {
	var errs []error
	if _, port, err := net.SplitHostPort(c.HTTPAddr); err != nil || port == "" {
		errs = append(errs, fmt.Errorf("HTTP_ADDR %q must be host:port", c.HTTPAddr))
	}
	if !strings.Contains(c.Region, "-") {
		errs = append(errs, fmt.Errorf("AWS_REGION %q is not a valid region", c.Region))
	}
	for name, ep := range map[string]string{"DYNAMODB_ENDPOINT": c.DynamoDBEndpoint, "SQS_ENDPOINT": c.SQSEndpoint} {
		if ep == "" {
			continue
		}
		u, err := url.Parse(ep)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s %q must be an http(s) URL", name, ep))
		}
	}
	if strings.ContainsAny(c.SQSQueueName, " /") {
		errs = append(errs, fmt.Errorf("SQS_QUEUE_NAME %q is invalid", c.SQSQueueName))
	}
	if !busNameRe.MatchString(c.EventBusName) {
		errs = append(errs, fmt.Errorf("EVENT_BUS_NAME %q is invalid", c.EventBusName))
	}
	if strings.ContainsAny(c.BusOutQueueName, " /") {
		errs = append(errs, fmt.Errorf("BUS_OUT_QUEUE_NAME %q is invalid", c.BusOutQueueName))
	}
	if !tableNameRe.MatchString(c.CasesTable) {
		errs = append(errs, fmt.Errorf("CASES_TABLE %q is invalid", c.CasesTable))
	}
	return errors.Join(errs...)
}

func (c Config) validateSecret() error {
	var errs []error
	switch {
	case c.WebhookSecret == "" && c.WebhookSecretParam != "":
		// fetched from SSM at start-up; length is checked after the fetch
	case len(c.WebhookSecret) < MinWebhookSecretLen:
		errs = append(errs, fmt.Errorf("WEBHOOK_SECRET (or WEBHOOK_SECRET_PARAM) is required and the secret must be at least %d bytes", MinWebhookSecretLen))
	}
	return errors.Join(errs...)
}

func (c Config) validateOrigin() error {
	switch {
	case c.OriginAuth == "" && c.OriginAuthParam != "":
		// fetched from SSM at start-up; length is checked after the fetch
	case len(c.OriginAuth) < MinWebhookSecretLen:
		return fmt.Errorf("ORIGIN_AUTH (or ORIGIN_AUTH_PARAM) is required and the secret must be at least %d bytes", MinWebhookSecretLen)
	}
	return nil
}
