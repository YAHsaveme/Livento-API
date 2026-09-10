package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
)

// downloadAndTranscodeToOgg downloads an audio file from a URL and converts it to Ogg Opus
func downloadAndTranscodeToOgg(ctx context.Context, audioURL string, sessionID string, segmentID string) (string, error) {
	// Create a temp directory for this session
	tmpDir := filepath.Join(os.TempDir(), "livento-agent", sessionID)
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create temp dir: %w", err)
	}

	inputPath := filepath.Join(tmpDir, fmt.Sprintf("%s_in", segmentID))
	outputPath := filepath.Join(tmpDir, fmt.Sprintf("%s_out.ogg", segmentID))

	// 1. Download the file
	req, err := http.NewRequestWithContext(ctx, "GET", audioURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to download audio: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to download audio, status: %d", resp.StatusCode)
	}

	inFile, err := os.Create(inputPath)
	if err != nil {
		return "", fmt.Errorf("failed to create input file: %w", err)
	}

	_, err = io.Copy(inFile, resp.Body)
	inFile.Close()
	if err != nil {
		return "", fmt.Errorf("failed to save downloaded audio: %w", err)
	}

	// 2. Transcode to Ogg Opus using ffmpeg
	// -c:a libopus: Use Opus codec
	// -page_duration 20: 20ms frames (standard for WebRTC)
	// -vn: No video
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-i", inputPath, "-c:a", "libopus", "-page_duration", "20", "-vn", outputPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ffmpeg transcode failed: %w, output: %s", err, string(out))
	}

	// We can delete the input file now
	os.Remove(inputPath)

	return outputPath, nil
}
