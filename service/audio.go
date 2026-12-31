package service

import (
	"fmt"
	"math"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/MoeForge/moego/base64"
)

func parseAudio(audioBase64 string, format string) (duration float64, err error) {
	audioData, err := base64.StdEncoding.DecodeString(audioBase64)
	if err != nil {
		return 0, fmt.Errorf("base64 decode error: %v", err)
	}

	var samplesCount int
	var sampleRate int

	switch strings.ToLower(strings.TrimSpace(format)) {
	case "pcm16", "pcm24":
		samplesCount = len(audioData) / 2 // 16位 = 2字节每样本
		sampleRate = 24000                // 24kHz
	case "pcm":
		// 百炼等平台实时音频输入的 pcm 为 16kHz 16位单声道，避免落入 8kHz 单字节默认分支导致 4 倍高估。
		samplesCount = len(audioData) / 2
		sampleRate = 16000
	case "g711_ulaw", "g711_alaw":
		samplesCount = len(audioData) // 8位 = 1字节每样本
		sampleRate = 8000             // 8kHz
	default:
		samplesCount = len(audioData) // 8位 = 1字节每样本
		sampleRate = 8000             // 8kHz
	}

	duration = float64(samplesCount) / float64(sampleRate)
	return duration, nil
}

// ConvertAudioDurationToTokens 按每分钟 1000 token（向上取整秒）将音频时长折算为计费 token，
// 并在发生单次配额饱和时记录到 relayInfo.QuotaClamp 供消费日志审计。
// @param relayInfo 当前请求上下文，可为 nil（仅跳过饱和审计挂载）。
// @param duration 音频时长（单位：秒）；非正数、NaN 或 Inf 统一返回 0。
// @return 折算后的音频计费 token 数量。
func ConvertAudioDurationToTokens(relayInfo *relaycommon.RelayInfo, duration float64) int {
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 {
		return 0
	}
	// 与离线转写（audio.go / token_counter.go）保持一致：ceil(duration) / 60 * 1000，
	// 饱和转换防止上游或异常字节数导致 int32 回绕。
	tokens, clamp := common.QuotaRoundChecked(math.Ceil(duration) / 60.0 * 1000)
	noteQuotaClamp(relayInfo, clamp)
	return tokens
}

func DecodeBase64AudioData(audioBase64 string) (string, error) {
	// 检查并移除 data:audio/xxx;base64, 前缀
	idx := strings.Index(audioBase64, ",")
	if idx != -1 {
		audioBase64 = audioBase64[idx+1:]
	}

	// 校验 Base64 数据
	_, err := base64.StdEncoding.ValidateString(audioBase64)
	if err != nil {
		return "", fmt.Errorf("base64 decode error: %v", err)
	}

	return audioBase64, nil
}
