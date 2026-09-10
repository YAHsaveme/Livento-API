package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	options := cliOptions{}
	flag.BoolVar(&options.Execute, "execute", false, "create a temporary grant and run the canary/load verification")
	flag.BoolVar(&options.AllowInsecureLocal, "allow-insecure-local", false, "allow HTTP only for localhost testing")
	flag.BoolVar(&options.AllowProduction, "allow-production", false, "allow a tightly capped production canary with a second confirmation")
	flag.IntVar(&options.Messages, "messages", 3, "number of unique synthetic comments to send (1-500)")
	flag.IntVar(&options.Concurrency, "concurrency", 1, "maximum concurrent requests (1-16)")
	flag.IntVar(&options.TargetRPS, "target-rps", 2, "target requests per second (1-20)")
	flag.DurationVar(&options.RequestTimeout, "request-timeout", 15*time.Second, "per-request timeout")
	flag.DurationVar(&options.P95Threshold, "p95-threshold", 1500*time.Millisecond, "maximum accepted p95 request latency")
	flag.Float64Var(&options.MaxErrorRate, "max-error-rate", 0, "maximum accepted request error rate (0-0.2)")
	flag.StringVar(&options.Source, "source", "tiktok_studio_companion", "normalized companion source")
	flag.Parse()

	config, err := loadProbeConfig(os.Getenv, options)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Configuration error:", err)
		os.Exit(2)
	}
	printPlan(config)
	if !config.Execute {
		fmt.Println("Plan validated. Re-run with -execute only for a dedicated release-test session.")
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := newHTTPRelayAPI(config.APIBaseURL, config.AccessToken, config.RequestTimeout)
	runner := newProbeRunner(api, os.Stdout)
	if _, err := runner.Run(ctx, config); err != nil {
		fmt.Fprintln(os.Stderr, "Comment relay canary failed:", err)
		os.Exit(1)
	}
	fmt.Println("Comment relay canary passed and its temporary credential was revoked.")
}

func printPlan(config probeConfig) {
	fmt.Println("LIVENTO comment relay canary plan")
	fmt.Println("API:", config.APIBaseURL)
	fmt.Println("Environment:", config.TargetEnvironment)
	fmt.Println("Messages:", config.Messages)
	fmt.Println("Concurrency:", config.Concurrency)
	fmt.Println("Target RPS:", config.TargetRPS)
	fmt.Println("P95 threshold:", config.P95Threshold)
	fmt.Printf("Maximum error rate: %.4f\n", config.MaxErrorRate)
	fmt.Println("Source:", config.Source)
	fmt.Println("Automatic grant revocation: true")
	fmt.Println("Secrets: loaded in memory and never printed")
}
