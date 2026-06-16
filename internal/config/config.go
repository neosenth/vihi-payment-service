// Package config loads vihi-payment-service configuration from the environment.
// It mirrors the conventions of vihi-gig-service/internal/config.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully-resolved service configuration.
type Config struct {
	Service  ServiceConfig
	Database DatabaseConfig
	Payment  PaymentConfig
	NATS     NATSConfig
	Upstream UpstreamConfig
}

// ServiceConfig holds HTTP server + service-identity settings.
type ServiceConfig struct {
	Name             string
	Host             string
	Port             int
	Environment      string
	EnableReflection bool
}

// DatabaseConfig holds the PostgreSQL connection settings.
type DatabaseConfig struct {
	Host            string
	Port            int
	User            string
	Password        string
	Name            string
	SSLMode         string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// DSN renders a libpq connection string.
func (d DatabaseConfig) DSN() string {
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		d.Host, d.Port, d.User, d.Password, d.Name, d.SSLMode)
}

// PaymentConfig selects the PaymentProvider adapter and its parameters.
// PAYMENT_PROVIDER chooses the implementation (mock today; razorpay/cashfree
// later) with NO code change outside internal/payment. PlatformFeeBPS is the
// all-inclusive fee charged to the CUSTOMER on top of the provider's price
// (max 10%); the provider always receives their full quote.
// See PIVOT_IMPLEMENTATION_PLAN.md §2.6 / §2.7.
type PaymentConfig struct {
	Provider        string        // mock | razorpay | cashfree
	MockMode        string        // instant | delayed | fail
	MockSettleDelay time.Duration // delay before settling in "delayed" mock mode
	PlatformFeeBPS  int           // buyer-side fee in basis points (1000 = 10%)
	AdvanceBPS      int           // advance share in basis points (10000 = full-in-escrow)
	Currency        string

	// Real-PSP secret slots (Stage D only; unused under mock; never logged).
	RazorpayKeyID       string
	RazorpayKeySecret   string
	WebhookSigningSecret string
}

// NATSConfig holds the JetStream connection + the payment-events subject the
// service publishes to (consumed by gig-service). It also carries the
// account-deletion subject for the redact-not-delete worker.
type NATSConfig struct {
	Servers              []string
	AuthToken            string
	Durable              string
	PaymentEventsSubject string
	UserEventsSubject    string
}

// UpstreamConfig holds base URLs for service-to-service Internal* RPCs.
type UpstreamConfig struct {
	UserServiceBaseURL string
	GigServiceBaseURL  string
}

// Load reads configuration from the environment, applying defaults, and
// validates it.
func Load() (*Config, error) {
	cfg := &Config{
		Service: ServiceConfig{
			Name:             getenv("SERVICE_NAME", "vihi-payment-service"),
			Host:             getenv("SERVICE_HOST", "0.0.0.0"),
			Port:             getenvInt("SERVICE_PORT", 8025),
			Environment:      getenv("ENVIRONMENT", "development"),
			EnableReflection: getenvBool("SERVICE_ENABLE_REFLECTION", true),
		},
		Database: DatabaseConfig{
			Host:            getenv("DB_HOST", "localhost"),
			Port:            getenvInt("DB_PORT", 5432),
			User:            getenv("DB_USER", "vihi"),
			Password:        getenv("DB_PASSWORD", "vihi"),
			Name:            getenv("DB_NAME", "vihi_payment_db"),
			SSLMode:         getenv("DB_SSLMODE", "disable"),
			MaxOpenConns:    getenvInt("DB_MAX_OPEN_CONNS", 25),
			MaxIdleConns:    getenvInt("DB_MAX_IDLE_CONNS", 5),
			ConnMaxLifetime: getenvDuration("DB_CONN_MAX_LIFETIME", 5*time.Minute),
		},
		Payment: PaymentConfig{
			Provider:             getenv("PAYMENT_PROVIDER", "mock"),
			MockMode:             getenv("PAYMENT_MOCK_MODE", "instant"),
			MockSettleDelay:      getenvDuration("PAYMENT_MOCK_SETTLE_DELAY", 10*time.Second),
			PlatformFeeBPS:       getenvInt("PAYMENT_PLATFORM_FEE_BPS", 1000), // 10% all-in
			AdvanceBPS:           getenvInt("PAYMENT_ADVANCE_BPS", 10000),     // full-in-escrow
			Currency:             getenv("PAYMENT_CURRENCY", "INR"),
			RazorpayKeyID:        getenv("PAYMENT_RAZORPAY_KEY_ID", ""),
			RazorpayKeySecret:    getenv("PAYMENT_RAZORPAY_KEY_SECRET", ""),
			WebhookSigningSecret: getenv("PAYMENT_WEBHOOK_SIGNING_SECRET", ""),
		},
		NATS: NATSConfig{
			Servers:              getenvStrings("NATS_SERVERS", nil),
			AuthToken:            getenv("NATS_AUTH_TOKEN", ""),
			Durable:              getenv("NATS_DURABLE", "vihi-payment-service-group"),
			PaymentEventsSubject: getenv("NATS_SUBJECT_PAYMENT_EVENTS", "vihi.payment.events.v1"),
			UserEventsSubject:    getenv("NATS_SUBJECT_USER_EVENTS", "vihi.user.account_deletion.purge_requested"),
		},
		Upstream: UpstreamConfig{
			UserServiceBaseURL: getenv("USER_SERVICE_BASE_URL", "http://localhost:8001"),
			GigServiceBaseURL:  getenv("GIG_SERVICE_BASE_URL", "http://localhost:8011"),
		},
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks invariants that must hold before the service starts.
func (c *Config) Validate() error {
	switch c.Payment.Provider {
	case "mock", "razorpay", "cashfree":
	default:
		return fmt.Errorf("invalid PAYMENT_PROVIDER %q (want mock|razorpay|cashfree)", c.Payment.Provider)
	}
	if c.Payment.PlatformFeeBPS < 0 || c.Payment.PlatformFeeBPS > 1000 {
		return fmt.Errorf("PAYMENT_PLATFORM_FEE_BPS %d out of range (0..1000 = max 10%%)", c.Payment.PlatformFeeBPS)
	}
	if c.Payment.AdvanceBPS <= 0 || c.Payment.AdvanceBPS > 10000 {
		return fmt.Errorf("PAYMENT_ADVANCE_BPS %d out of range (1..10000)", c.Payment.AdvanceBPS)
	}
	return nil
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getenvBool(key string, def bool) bool {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func getenvDuration(key string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// getenvStrings splits a comma-separated env var into a trimmed slice.
func getenvStrings(key string, def []string) []string {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
