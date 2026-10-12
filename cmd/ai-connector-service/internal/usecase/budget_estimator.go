package usecase

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type BudgetCostRates struct {
	BaseRequestMicros     int64
	TextPerThousandMicros int64
	AudioPerSecondMicros  int64
	VideoPerSecondMicros  int64
	ImagePerItemMicros    int64
	FramesPerSecondMicros int64
	// Optional per-provider runtime estimate, independent of generated media rates.
	// Zero retains the legacy audio+video estimate until an operator configures it.
	RuntimePerSecondMicros int64
}

func DefaultBudgetCostRates() BudgetCostRates {
	return BudgetCostRates{
		BaseRequestMicros: 500, TextPerThousandMicros: 2_000, AudioPerSecondMicros: 20_000,
		VideoPerSecondMicros: 100_000, ImagePerItemMicros: 40_000, FramesPerSecondMicros: 30_000,
	}
}

type BudgetCostEstimate struct {
	OriginalMicros   int64
	DowngradedMicros int64
	DurationSeconds  int64
	CharacterCount   int
	ImageCount       int
}

func (e BudgetCostEstimate) OriginalUSD() string   { return microsUSD(e.OriginalMicros) }
func (e BudgetCostEstimate) DowngradedUSD() string { return microsUSD(e.DowngradedMicros) }

type BudgetEstimator struct{ rates BudgetCostRates }

func NewBudgetEstimator(rates BudgetCostRates) *BudgetEstimator {
	rates.BaseRequestMicros = nonNegative(rates.BaseRequestMicros)
	rates.TextPerThousandMicros = nonNegative(rates.TextPerThousandMicros)
	rates.AudioPerSecondMicros = nonNegative(rates.AudioPerSecondMicros)
	rates.VideoPerSecondMicros = nonNegative(rates.VideoPerSecondMicros)
	rates.ImagePerItemMicros = nonNegative(rates.ImagePerItemMicros)
	rates.FramesPerSecondMicros = nonNegative(rates.FramesPerSecondMicros)
	rates.RuntimePerSecondMicros = nonNegative(rates.RuntimePerSecondMicros)
	return &BudgetEstimator{rates: rates}
}

func (e *BudgetEstimator) EstimateGeneration(input domain.GenerationInput, config domain.GenerationConfig) BudgetCostEstimate {
	characters := utf8.RuneCountInString(input.Script)
	duration := generationDurationSeconds(input)
	imageCount := len(input.SceneBreakdown)
	if imageCount == 0 && config.Output.Images {
		imageCount = 1
	}
	original := e.estimate(characters, duration, imageCount, config.Output.Text, config.Output.Audio, config.Output.Images, config.Output.Video, config.Output.Frames)
	downgraded := e.estimate(characters, duration, 0, config.Output.Text, config.Output.Audio, false, false, false)
	return BudgetCostEstimate{OriginalMicros: original, DowngradedMicros: downgraded, DurationSeconds: duration, CharacterCount: characters, ImageCount: imageCount}
}

func (e *BudgetEstimator) EstimateLiveChat(request domain.LiveChatInputRequest) BudgetCostEstimate {
	characters := utf8.RuneCountInString(request.Input.Message)
	duration := maxInt64(3, int64(math.Ceil(float64(maxInt(1, characters))/15)))
	output := request.OutputRequested
	original := e.estimate(characters, duration, 0, output.Text, output.Audio, false, output.Video, false)
	downgraded := e.estimate(characters, duration, 0, output.Text, output.Audio, false, false, false)
	return BudgetCostEstimate{OriginalMicros: original, DowngradedMicros: downgraded, DurationSeconds: duration, CharacterCount: characters}
}

func (e *BudgetEstimator) EstimateRuntimeSession(durationSeconds int64) BudgetCostEstimate {
	durationSeconds = maxInt64(1, durationSeconds)
	// The runtime continuously produces audio/video. There is no safe
	// downgrade profile at this boundary, so both estimates intentionally
	// match; a policy downgrade is handled as a lock by BudgetGuard.
	total := e.estimate(0, durationSeconds, 0, false, true, false, true, false)
	if e.rates.RuntimePerSecondMicros > 0 {
		total = saturatingAdd(e.rates.BaseRequestMicros, saturatingMultiply(durationSeconds, e.rates.RuntimePerSecondMicros))
	}
	return BudgetCostEstimate{
		OriginalMicros:   total,
		DowngradedMicros: total,
		DurationSeconds:  durationSeconds,
	}
}

func (e *BudgetEstimator) estimate(characters int, duration int64, images int, text, audio, image, video, frames bool) int64 {
	if e == nil {
		return 0
	}
	total := e.rates.BaseRequestMicros
	if text {
		total = saturatingAdd(total, saturatingMultiply(int64((characters+999)/1000), e.rates.TextPerThousandMicros))
	}
	if audio {
		total = saturatingAdd(total, saturatingMultiply(duration, e.rates.AudioPerSecondMicros))
	}
	if image {
		total = saturatingAdd(total, saturatingMultiply(int64(images), e.rates.ImagePerItemMicros))
	}
	if video {
		total = saturatingAdd(total, saturatingMultiply(duration, e.rates.VideoPerSecondMicros))
	}
	if frames {
		total = saturatingAdd(total, saturatingMultiply(duration, e.rates.FramesPerSecondMicros))
	}
	return total
}

func generationDurationSeconds(input domain.GenerationInput) int64 {
	var durationMS int64
	for _, scene := range input.SceneBreakdown {
		if scene.DurationMS > 0 {
			durationMS = saturatingAdd(durationMS, int64(scene.DurationMS))
		}
	}
	if durationMS > 0 {
		return maxInt64(1, (durationMS+999)/1000)
	}
	words := len(strings.Fields(input.Script))
	return maxInt64(1, int64(math.Ceil(float64(maxInt(1, words))/2.5)))
}

func microsUSD(micros int64) string {
	if micros < 0 {
		micros = 0
	}
	return fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000)
}

func saturatingAdd(left, right int64) int64 {
	if left < 0 || right < 0 || left > math.MaxInt64-right {
		return math.MaxInt64
	}
	return left + right
}

func saturatingMultiply(left, right int64) int64 {
	if left <= 0 || right <= 0 {
		return 0
	}
	if left > math.MaxInt64/right {
		return math.MaxInt64
	}
	return left * right
}

func nonNegative(value int64) int64 {
	if value < 0 {
		return 0
	}
	return value
}
func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}
func maxInt64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
