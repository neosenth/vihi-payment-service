// Package config loads vihi-payment-service configuration from the environment.
// It mirrors the conventions of vihi-gig-service/internal/config.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config is the fully-resolved service configuration.
type Config struct {
	Service  ServiceConfig
	Database DatabaseConfig
	Payment  PaymentConfig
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
			Provider:        getenv("PAYMENT_PROVIDER", "mock"),
			MockMode:        getenv("PAYMENT_MOCK_MODE", "instant"),
			MockSettleDelay: getenvDuration("PAYMENT_MOCK_SETTLE_DELAY", 10*time.Second),
			PlatformFeeBPS:  getenvInt("PAYMENT_PLATFORM_FEE_BPS", 1000), // 10% all-in
			AdvanceBPS:      getenvInt("PAYMENT_ADVANCE_BPS", 10000),     // full-in-escrow
			Currency:        getenv("PAYMENT_CURRENCY", "INR"),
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
