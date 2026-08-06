package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"connectrpc.com/grpcreflect"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/neosenth/vihi-payment-service/internal/accountdeletion"
	"github.com/neosenth/vihi-payment-service/internal/config"
	"github.com/neosenth/vihi-payment-service/internal/handler"
	"github.com/neosenth/vihi-payment-service/internal/payment"
	"github.com/neosenth/vihi-payment-service/internal/repository"
	"github.com/neosenth/vihi-payment-service/internal/service"
	natspkg "github.com/neosenth/vihi-payment-service/pkg/nats"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

// vihi-payment-service is the standalone payment / escrow / payout / refund /
// ledger rail for ViHi. It exposes payment.v1.PaymentService (public) and
// payment.v1.InternalPaymentService (service-to-service) behind a
// PaymentProvider ports-&-adapters seam (MockPaymentProvider by default).
//
// This file is the service bootstrap. It mirrors the structure of
// vihi-booking-service/cmd/server/main.go: config -> DB pool -> repositories ->
// PaymentProvider (selected from cfg.Payment.Provider) -> NATS publisher ->
// service -> Connect handlers (public + internal) on the h2c mux + grpcreflect
// + account-deletion worker. The server is HTTP/2 (h2c) ready.
func main() {
	log.Println("Starting vihi-payment-service...")

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}
	log.Printf("Environment: %s | payment provider: %s", cfg.Service.Environment, cfg.Payment.Provider)

	db, err := connectDB(cfg.Database)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()
	log.Println("Connected to PostgreSQL")

	// Repository
	repo := repository.NewRepository(db)

	// Optional NATS producer for payment internal events (consumed by booking-service).
	var producer *natspkg.Producer
	if len(cfg.NATS.Servers) > 0 && cfg.NATS.PaymentEventsSubject != "" {
		producer, err = natspkg.NewProducer(cfg.NATS.Servers, cfg.NATS.AuthToken, cfg.NATS.PaymentEventsSubject)
		if err != nil {
			log.Fatalf("Failed to create payment events NATS producer: %v", err)
		}
		defer producer.Close()
		log.Printf("Payment events NATS producer initialized: subject=%s", cfg.NATS.PaymentEventsSubject)
	} else {
		log.Println("NATS not configured; payment event publishing disabled")
	}

	var emit payment.EmitFunc
	if producer != nil {
		emit = producer.EmitFunc()
	}

	// PaymentProvider (mock today; razorpay/cashfree return an explicit
	// unimplemented error — never a fake — PIVOT_IMPLEMENTATION_PLAN.md §2.6).
	provider, err := payment.NewProvider(payment.ProviderParams{
		Provider:    cfg.Payment.Provider,
		MockMode:    cfg.Payment.MockMode,
		Currency:    cfg.Payment.Currency,
		SettleDelay: cfg.Payment.MockSettleDelay,
		Emit:        emit,
	})
	if err != nil {
		log.Fatalf("Failed to construct payment provider: %v", err)
	}
	log.Printf("Payment provider initialized: %s (mock mode=%s)", provider.Name(), cfg.Payment.MockMode)

	// Domain service
	paymentSvc := service.NewPaymentService(repo, provider, emit, service.Config{
		Provider:       cfg.Payment.Provider,
		PlatformFeeBPS: cfg.Payment.PlatformFeeBPS,
		Currency:       cfg.Payment.Currency,
	})

	// Connect handlers (no auth interceptor: PaymentService is gateway-fronted,
	// InternalPaymentService is machine-only behind the network boundary).
	paymentHandler := handler.NewPaymentHandler(paymentSvc)
	internalHandler := handler.NewInternalPaymentHandler(paymentSvc)
	interceptors := connect.WithInterceptors()

	publicPath, publicConnectHandler := handler.NewPaymentServiceHandler(paymentHandler, interceptors)
	internalPath, internalConnectHandler := handler.NewInternalPaymentServiceHandler(internalHandler, interceptors)

	mux := http.NewServeMux()
	mux.Handle(publicPath, publicConnectHandler)
	mux.Handle(internalPath, internalConnectHandler)

	// gRPC reflection for gateway discovery (both service names).
	if cfg.Service.EnableReflection {
		reflector := grpcreflect.NewStaticReflector(
			handler.PaymentServiceName,
			handler.InternalPaymentServiceName,
		)
		mux.Handle(grpcreflect.NewHandlerV1(reflector))
		mux.Handle(grpcreflect.NewHandlerV1Alpha(reflector))
		log.Printf("gRPC reflection enabled for %s & %s", handler.PaymentServiceName, handler.InternalPaymentServiceName)
	}

	// Account-deletion worker (redact-not-delete financial rows).
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	deletionWorker := accountdeletion.NewWorker(db, cfg.NATS.Servers, cfg.NATS.AuthToken, cfg.NATS.UserEventsSubject)
	if err := deletionWorker.Start(workerCtx); err != nil {
		log.Printf("Account deletion worker disabled: %v", err)
	} else {
		defer deletionWorker.Stop()
		log.Println("Account deletion worker started")
	}

	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		writeReadiness(w, []readinessCheck{
			readyCheck("database", pingReady(r.Context(), db.PingContext)),
		})
	})

	addr := fmt.Sprintf("%s:%d", cfg.Service.Host, cfg.Service.Port)
	server := &http.Server{
		Addr:         addr,
		Handler:      h2c.NewHandler(mux, &http2.Server{}),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("Server listening on %s", addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("Server forced to shutdown: %v", err)
	}
	log.Println("Server stopped")
}

func connectDB(cfg config.DatabaseConfig) (*sqlx.DB, error) {
	// Open, not Connect: sqlx.Connect dials immediately, and on scale-to-zero that
	// means every bot that cold-starts the container wakes Postgres before anyone
	// has asked for data. database/sql pools lazily, so the first real query
	// dials. Connectivity is still proven before traffic shifts -- the
	// vihi-migrate job runs against this same database on every deploy.
	// See LAZY_DB_PLAN.md.
	db, err := sqlx.Open("postgres", cfg.DSN())
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	return db, nil
}

type readinessCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type readinessResponse struct {
	Status string           `json:"status"`
	Checks []readinessCheck `json:"checks"`
}

func readyCheck(name string, fn func() error) readinessCheck {
	if err := fn(); err != nil {
		return readinessCheck{Name: name, Status: "fail", Detail: err.Error()}
	}
	return readinessCheck{Name: name, Status: "ok"}
}

func pingReady(ctx context.Context, fn func(context.Context) error) func() error {
	return func() error {
		readyCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return fn(readyCtx)
	}
}

func writeReadiness(w http.ResponseWriter, checks []readinessCheck) {
	status := http.StatusOK
	body := readinessResponse{Status: "ok", Checks: checks}
	for _, check := range checks {
		if check.Status != "ok" {
			status = http.StatusServiceUnavailable
			body.Status = "fail"
			break
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
