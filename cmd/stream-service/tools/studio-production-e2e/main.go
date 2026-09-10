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
	flag.BoolVar(&options.Execute, "execute", false, "perform the provider, LiveKit, egress and storage verification")
	flag.BoolVar(&options.Sandbox, "sandbox", true, "request provider sandbox mode")
	flag.BoolVar(&options.KeepResources, "keep-resources", false, "leave the E2E session active for operator inspection")
	flag.BoolVar(&options.AllowInsecureLocal, "allow-insecure-local", false, "allow HTTP and WS only for localhost testing")
	flag.DurationVar(&options.MediaTimeout, "media-timeout", 45*time.Second, "maximum wait for video RTP from each KOL")
	flag.DurationVar(&options.EgressTimeout, "egress-timeout", 90*time.Second, "maximum wait for egress state changes")
	flag.DurationVar(&options.RecordingTimeout, "recording-timeout", 2*time.Minute, "maximum wait for the managed recording artifact")
	flag.DurationVar(&options.SpeechTimeout, "speech-timeout", 45*time.Second, "maximum wait for a viewer comment to complete a Director speech turn")
	flag.DurationVar(&options.HoldDuration, "hold-duration", 10*time.Second, "time to keep the verified stream live before cleanup")
	flag.Parse()

	config, err := loadProbeConfig(os.Getenv, options)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Configuration error:", err)
		os.Exit(2)
	}
	printPlan(config)
	if !config.Execute {
		fmt.Println("Plan validated. Re-run with -execute after reviewing production impact.")
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := newHTTPLiventoAPI(config.APIBaseURL, config.AccessToken, 30*time.Second)
	media := liveKitMediaVerifier{allowInsecureLocal: config.AllowInsecureLocal}
	runner := newProbeRunner(api, media, os.Stdout)
	if err := runner.Run(ctx, config); err != nil {
		fmt.Fprintln(os.Stderr, "Production E2E failed:", err)
		os.Exit(1)
	}
	fmt.Println("Production E2E passed without exposing access or media tokens.")
}

func printPlan(config probeConfig) {
	mode := "managed recording only"
	if len(config.DestinationIDs) > 0 {
		mode = fmt.Sprintf("managed recording plus %d backend-managed destination(s)", len(config.DestinationIDs))
	}
	fmt.Println("LIVENTO Studio production E2E plan")
	fmt.Println("API:", config.APIBaseURL)
	fmt.Println("KOL count:", len(config.Cast))
	fmt.Println("Provider sandbox:", boolLabel(config.Sandbox))
	fmt.Println("Output mode:", mode)
	fmt.Println("Director comment-to-speech gate: required, timeout", config.SpeechTimeout)
	fmt.Println("Automatic cleanup:", boolLabel(!config.KeepResources))
	fmt.Println("Secrets: loaded from environment and never printed")
}
