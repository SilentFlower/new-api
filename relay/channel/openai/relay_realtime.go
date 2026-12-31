package openai

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	realtimeWSWriteTimeout         = 10 * time.Second
	realtimeWSErrorWriteTimeout    = 2 * time.Second
	realtimeWSCloseWriteTimeout    = time.Second
	dashScopeDefaultBytesPerSecond = 32000.0 // 16kHz、16位、单声道 PCM
	dashScope8kBytesPerSecond      = 16000.0 // 8kHz、16位、单声道 PCM
)

type dashScopeEnvelope struct {
	Header  *dashScopeHeader  `json:"header"`
	Payload *dashScopePayload `json:"payload"`
}

type dashScopeHeader struct {
	Action string `json:"action"`
	Event  string `json:"event"`
	TaskID string `json:"task_id"`
}

type dashScopePayload struct {
	Model      string                    `json:"model"`
	Parameters *dashScopeAudioParameters `json:"parameters"`
	Usage      *dashScopeUsage           `json:"usage"`
}

type dashScopeAudioParameters struct {
	Format     string `json:"format"`
	SampleRate int    `json:"sample_rate"`
}

type dashScopeUsage struct {
	Duration *float64 `json:"duration"`
}

type dashScopeTaskState struct {
	reportedDuration    float64
	hasReportedDuration bool
	audioBytes          int64
	bytesPerSecond      float64
}

func (s *dashScopeTaskState) effectiveDuration() float64 {
	if s.hasReportedDuration {
		return s.reportedDuration
	}
	if s.audioBytes > 0 && s.bytesPerSecond > 0 {
		return float64(s.audioBytes) / s.bytesPerSecond
	}
	return 0
}

func (s *dashScopeTaskState) reserveDuration(extraBytes int64) float64 {
	bytes := s.audioBytes
	if extraBytes > 0 {
		if bytes > math.MaxInt64-extraBytes {
			bytes = math.MaxInt64
		} else {
			bytes += extraBytes
		}
	}
	byteSec := 0.0
	if bytes > 0 && s.bytesPerSecond > 0 {
		byteSec = float64(bytes) / s.bytesPerSecond
	}
	if s.hasReportedDuration {
		return max(s.reportedDuration, byteSec)
	}
	return byteSec
}

type dashScopeUsageTracker struct {
	completedDuration float64
	activeTaskID      string
	tasks             map[string]*dashScopeTaskState
}

func dashScopeBytesPerSecond(params *dashScopeAudioParameters) float64 {
	if params != nil {
		format := strings.ToLower(strings.TrimSpace(params.Format))
		// 仅采信明确的 8kHz PCM/WAV，不采信任意超大 sample_rate，避免构造参数逃避断连字节估算计费。
		if (format == "" || format == "pcm" || format == "wav") && params.SampleRate == 8000 {
			return dashScope8kBytesPerSecond
		}
	}
	return dashScopeDefaultBytesPerSecond
}

func (t *dashScopeUsageTracker) ensureTasks() {
	if t.tasks == nil {
		t.tasks = make(map[string]*dashScopeTaskState)
	}
}

func (t *dashScopeUsageTracker) startTask(taskID string, params *dashScopeAudioParameters) {
	t.ensureTasks()
	if prev, exists := t.tasks[taskID]; exists {
		t.completedDuration += prev.effectiveDuration()
	}
	t.tasks[taskID] = &dashScopeTaskState{
		bytesPerSecond: dashScopeBytesPerSecond(params),
	}
	t.activeTaskID = taskID
}

func (t *dashScopeUsageTracker) taskFor(taskID string) *dashScopeTaskState {
	t.ensureTasks()
	key := taskID
	if key == "" {
		key = t.activeTaskID
	}
	if task, ok := t.tasks[key]; ok {
		return task
	}
	if t.activeTaskID != "" {
		if task, ok := t.tasks[t.activeTaskID]; ok {
			return task
		}
	}
	task := &dashScopeTaskState{bytesPerSecond: dashScopeDefaultBytesPerSecond}
	t.tasks[key] = task
	if t.activeTaskID == "" {
		t.activeTaskID = key
	}
	return task
}

func (t *dashScopeUsageTracker) addAudioBytes(n int64) {
	if n <= 0 {
		return
	}
	task := t.taskFor(t.activeTaskID)
	if task.audioBytes > math.MaxInt64-n {
		task.audioBytes = math.MaxInt64
	} else {
		task.audioBytes += n
	}
}

func (t *dashScopeUsageTracker) recordDuration(taskID string, duration float64) bool {
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 {
		return false
	}
	task := t.taskFor(taskID)
	// 百炼 result-generated / task-finished 中的 duration 为任务内累计值，覆盖取末值而非相加。
	task.reportedDuration = duration
	task.hasReportedDuration = true
	return true
}

func (t *dashScopeUsageTracker) finishTask(taskID string, duration *float64) {
	if duration != nil {
		t.recordDuration(taskID, *duration)
	}
	key := taskID
	if key == "" {
		key = t.activeTaskID
	}
	if task, ok := t.tasks[key]; ok {
		t.completedDuration += task.effectiveDuration()
		delete(t.tasks, key)
		if t.activeTaskID == key {
			t.activeTaskID = ""
		}
	}
}

func (t *dashScopeUsageTracker) finalDuration() float64 {
	total := t.completedDuration
	for _, task := range t.tasks {
		total += task.effectiveDuration()
	}
	return total
}

func (t *dashScopeUsageTracker) estimatedReserveDuration(pendingBytes int64) float64 {
	total := t.completedDuration
	if len(t.tasks) == 0 {
		if pendingBytes > 0 {
			total += float64(pendingBytes) / dashScopeDefaultBytesPerSecond
		}
		return total
	}
	appliedPending := false
	for key, task := range t.tasks {
		if !appliedPending && pendingBytes > 0 && (key == t.activeTaskID || t.activeTaskID == "") {
			total += task.reserveDuration(pendingBytes)
			appliedPending = true
		} else {
			total += task.reserveDuration(0)
		}
	}
	if !appliedPending && pendingBytes > 0 {
		total += float64(pendingBytes) / dashScopeDefaultBytesPerSecond
	}
	return total
}

func (t *dashScopeUsageTracker) hasActivity() bool {
	if t.completedDuration > 0 {
		return true
	}
	for _, task := range t.tasks {
		if task.hasReportedDuration || task.audioBytes > 0 {
			return true
		}
	}
	return false
}

func validateAndRewriteDashScopeRunTask(info *relaycommon.RelayInfo, message []byte, env *dashScopeEnvelope) ([]byte, *types.NewAPIError) {
	if env == nil || env.Header == nil || env.Header.Action != "run-task" {
		return message, nil
	}
	reqModel := ""
	if env.Payload != nil {
		reqModel = strings.TrimSpace(env.Payload.Model)
	}
	if reqModel == "" {
		return nil, types.NewErrorWithStatusCode(
			errors.New("run-task payload.model is required"),
			types.ErrorCodeInvalidRequest,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
			types.ErrOptionWithNoRecordErrorLog(),
		)
	}

	originModel := strings.TrimSpace(info.OriginModelName)
	upstreamModel := strings.TrimSpace(info.UpstreamModelName)
	if upstreamModel == "" {
		upstreamModel = originModel
	}
	if reqModel == upstreamModel {
		return message, nil
	}
	// 渠道配置了模型映射时，允许客户端继续传对外原模型名并自动改写为上游映射模型名。
	if originModel != "" && reqModel == originModel {
		rewritten, err := sjson.SetBytes(message, "payload.model", upstreamModel)
		if err != nil {
			return nil, types.NewErrorWithStatusCode(
				fmt.Errorf("failed to rewrite run-task payload.model: %w", err),
				types.ErrorCodeInvalidRequest,
				http.StatusBadRequest,
				types.ErrOptionWithSkipRetry(),
				types.ErrOptionWithNoRecordErrorLog(),
			)
		}
		return rewritten, nil
	}

	expected := originModel
	if expected == "" {
		expected = upstreamModel
	}
	return nil, types.NewErrorWithStatusCode(
		fmt.Errorf("run-task payload.model %q does not match connection model %q", reqModel, expected),
		types.ErrorCodeInvalidRequest,
		http.StatusBadRequest,
		types.ErrOptionWithSkipRetry(),
		types.ErrOptionWithNoRecordErrorLog(),
	)
}

func addRealtimeUsage(dst *dto.RealtimeUsage, delta *dto.RealtimeUsage) {
	if dst == nil || delta == nil {
		return
	}
	inTokens := max(delta.InputTokens, 0)
	outTokens := max(delta.OutputTokens, 0)
	totalTokens := max(delta.TotalTokens, 0)
	// 兼容上游只返回 input_tokens / output_tokens 而省略 total_tokens 的场景，
	// 避免汇总用量 TotalTokens 为 0 误触发零用量分支。
	if totalTokens == 0 && (inTokens > 0 || outTokens > 0) {
		totalTokens = inTokens + outTokens
	}
	dst.TotalTokens += totalTokens
	dst.InputTokens += inTokens
	dst.OutputTokens += outTokens
	dst.InputTokenDetails.CachedTokens += max(delta.InputTokenDetails.CachedTokens, 0)
	dst.InputTokenDetails.CachedCreationTokens += max(delta.InputTokenDetails.CachedCreationTokens, 0)
	dst.InputTokenDetails.CacheWriteTokens += max(delta.InputTokenDetails.CacheWriteTokens, 0)
	dst.InputTokenDetails.TextTokens += max(delta.InputTokenDetails.TextTokens, 0)
	dst.InputTokenDetails.AudioTokens += max(delta.InputTokenDetails.AudioTokens, 0)
	dst.InputTokenDetails.ImageTokens += max(delta.InputTokenDetails.ImageTokens, 0)
	dst.InputTokenDetails.CacheCreationInputTokens += max(delta.InputTokenDetails.CacheCreationInputTokens, 0)
	dst.OutputTokenDetails.TextTokens += max(delta.OutputTokenDetails.TextTokens, 0)
	dst.OutputTokenDetails.AudioTokens += max(delta.OutputTokenDetails.AudioTokens, 0)
	dst.OutputTokenDetails.ImageTokens += max(delta.OutputTokenDetails.ImageTokens, 0)
	dst.OutputTokenDetails.ReasoningTokens += max(delta.OutputTokenDetails.ReasoningTokens, 0)
}

func toRealtimeAPIError(err error) *types.NewAPIError {
	if err == nil {
		return nil
	}
	var apiErr *types.NewAPIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return types.NewErrorWithStatusCode(
		err,
		types.ErrorCodeBadResponse,
		http.StatusInternalServerError,
		types.ErrOptionWithSkipRetry(),
		types.ErrOptionWithNoRecordErrorLog(),
	)
}

// OpenaiRealtimeHandler 负责实时 WebSocket 双向透传、二进制音频帧转发、
// 百炼流式识别模型校验与按秒计量，以及连接中的累计水位预扣。
// @param c 当前 Gin 请求上下文。
// @param info 包含客户端与上游 WebSocket 连接及计费会话的 RelayInfo。
// @return 零用量前置拒绝时返回非重试 NewAPIError；否则返回 (nil, 本次会话最终汇总用量)。
func OpenaiRealtimeHandler(c *gin.Context, info *relaycommon.RelayInfo) (*types.NewAPIError, *dto.RealtimeUsage) {
	if info == nil || info.ClientWs == nil || info.TargetWs == nil {
		return types.NewError(fmt.Errorf("invalid websocket connection"), types.ErrorCodeBadResponse), nil
	}

	info.IsStream = true
	clientConn := info.ClientWs
	targetConn := info.TargetWs

	clientDone := make(chan struct{})
	targetDone := make(chan struct{})
	errChan := make(chan error, 4)

	// 锁顺序固定为 reserveMu -> stateMu；读写锁 clientWriteMu / targetWriteMu 彼此独立，避免死锁。
	var stateMu sync.Mutex
	var reserveMu sync.Mutex
	localUsage := &dto.RealtimeUsage{}
	sumUsage := &dto.RealtimeUsage{}
	dashScope := &dashScopeUsageTracker{}
	lastReservedTarget := 0
	lastReservedBillableSec := 0.0
	var fatalAPIErr *types.NewAPIError
	fatalFromClient := false

	recordFatalError := func(apiErr *types.NewAPIError, fromClient bool) {
		if apiErr == nil {
			return
		}
		stateMu.Lock()
		if fatalAPIErr == nil {
			fatalAPIErr = apiErr
			fatalFromClient = fromClient
		}
		stateMu.Unlock()
	}

	reportTransportErr := func(err error) {
		if err == nil {
			return
		}
		select {
		case errChan <- err:
		default:
		}
	}

	// The request plugins answer the client and cancel upstream responses
	// from either reader, so each socket takes one writer at a time.
	var clientWriteMu, targetWriteMu sync.Mutex
	writeClientWithTimeout := func(messageType int, message []byte, timeout time.Duration) error {
		clientWriteMu.Lock()
		defer clientWriteMu.Unlock()
		if err := clientConn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		return helper.WssMessage(c, clientConn, messageType, message)
	}
	writeClient := func(messageType int, message []byte) error {
		return writeClientWithTimeout(messageType, message, realtimeWSWriteTimeout)
	}
	writeTarget := func(messageType int, message []byte) error {
		targetWriteMu.Lock()
		defer targetWriteMu.Unlock()
		if err := targetConn.SetWriteDeadline(time.Now().Add(realtimeWSWriteTimeout)); err != nil {
			return err
		}
		return helper.WssMessage(c, targetConn, messageType, message)
	}

	var closeTargetOnce sync.Once
	closeTargetOnly := func() {
		closeTargetOnce.Do(func() {
			_ = targetConn.Close()
		})
	}

	var closeSocketsOnce sync.Once
	closeSockets := func(closeCode int, closeReason string) {
		closeSocketsOnce.Do(func() {
			// gorilla 允许控制帧与数据写并发，无需争抢 clientWriteMu，防止慢客户端写阻塞拖死关闭流程。
			if closeCode != 0 {
				closeMsg := websocket.FormatCloseMessage(closeCode, closeReason)
				_ = clientConn.WriteControl(websocket.CloseMessage, closeMsg, time.Now().Add(realtimeWSCloseWriteTimeout))
			}
			closeTargetOnly()
			_ = clientConn.Close()
		})
	}

	// snapshotTokenCountInfo 复制跨协程共享的音频格式/工具配置，避免 CountTokenRealtime 出现数据竞争。
	snapshotTokenCountInfo := func() *relaycommon.RelayInfo {
		stateMu.Lock()
		defer stateMu.Unlock()
		var tools []dto.RealTimeTool
		if len(info.RealtimeTools) > 0 {
			tools = make([]dto.RealTimeTool, len(info.RealtimeTools))
			copy(tools, info.RealtimeTools)
		}
		return &relaycommon.RelayInfo{
			InputAudioFormat:  info.InputAudioFormat,
			OutputAudioFormat: info.OutputAudioFormat,
			RealtimeTools:     tools,
			IsFirstRequest:    info.IsFirstRequest,
		}
	}

	// buildCumulativeUsageLocked 组装截至目前的累计用量快照（OpenAI 累计 + 百炼时长估算/实报）。
	buildCumulativeUsageLocked := func(extraDuration float64, recordClamp bool) dto.RealtimeUsage {
		snapshot := *sumUsage
		if extraDuration > 0 {
			var clampInfo *relaycommon.RelayInfo
			if recordClamp {
				clampInfo = info
			}
			audioTokens := service.ConvertAudioDurationToTokens(clampInfo, extraDuration)
			snapshot.TotalTokens += audioTokens
			snapshot.InputTokens += audioTokens
			snapshot.InputTokenDetails.AudioTokens += audioTokens
		}
		return snapshot
	}

	// reserveCumulativeQuota 串行执行累计水位预扣，返回本次相比上次预扣的新增配额。
	reserveCumulativeQuota := func(snapshot dto.RealtimeUsage) (int, *types.NewAPIError) {
		reserveMu.Lock()
		defer reserveMu.Unlock()

		targetQuota, err := service.PreWssConsumeQuota(c, info, &snapshot)
		if err != nil {
			return 0, toRealtimeAPIError(err)
		}
		turnDelta := max(targetQuota-lastReservedTarget, 0)
		if targetQuota > lastReservedTarget {
			lastReservedTarget = targetQuota
		}
		return turnDelta, nil
	}

	// reserveDashScopeIfNeeded 按整秒水位节流执行百炼音频流预扣，避免每 100ms 二进制分片高频访问存储。
	reserveDashScopeIfNeeded := func(pendingBytes int64) *types.NewAPIError {
		reserveMu.Lock()
		defer reserveMu.Unlock()

		stateMu.Lock()
		estDuration := dashScope.estimatedReserveDuration(pendingBytes)
		billableSec := 0.0
		if estDuration > 0 && !math.IsNaN(estDuration) && !math.IsInf(estDuration, 0) {
			billableSec = math.Ceil(estDuration)
		}
		if billableSec <= lastReservedBillableSec {
			stateMu.Unlock()
			return nil
		}
		snapshot := buildCumulativeUsageLocked(estDuration, false)
		stateMu.Unlock()

		targetQuota, err := service.PreWssConsumeQuota(c, info, &snapshot)
		if err != nil {
			return toRealtimeAPIError(err)
		}
		if targetQuota > lastReservedTarget {
			lastReservedTarget = targetQuota
		}
		if billableSec > lastReservedBillableSec {
			lastReservedBillableSec = billableSec
		}
		return nil
	}

	plugins := requestplugin.NewRealtime(c, info, func(message []byte) {
		if err := writeClient(websocket.TextMessage, message); err != nil {
			reportTransportErr(fmt.Errorf("error writing to client: %v", err))
		}
	}, func(message []byte) {
		if err := writeTarget(websocket.TextMessage, message); err != nil {
			reportTransportErr(fmt.Errorf("error writing to target: %v", err))
		}
	})
	if plugins != nil {
		// The consume log reads what the plugins did once the session ends.
		defer plugins.Close(info)
	}

	var wg sync.WaitGroup
	wg.Add(2)

	gopool.Go(func() {
		defer wg.Done()
		defer close(clientDone)
		defer func() {
			if r := recover(); r != nil {
				reportTransportErr(fmt.Errorf("panic in client reader: %v", r))
			}
		}()
		for {
			select {
			case <-c.Done():
				return
			default:
				messageType, message, err := clientConn.ReadMessage()
				if err != nil {
					if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
						reportTransportErr(fmt.Errorf("error reading from client: %v", err))
					}
					return
				}

				if messageType == websocket.BinaryMessage {
					// 二进制音频帧先验额再转发：余额不足时拒绝转发当前帧，不计入已转发字节。
					if apiErr := reserveDashScopeIfNeeded(int64(len(message))); apiErr != nil {
						recordFatalError(apiErr, true)
						return
					}
					if err = writeTarget(websocket.BinaryMessage, message); err != nil {
						reportTransportErr(fmt.Errorf("error writing binary message to target: %v", err))
						return
					}
					stateMu.Lock()
					dashScope.addAudioBytes(int64(len(message)))
					stateMu.Unlock()
					continue
				}

				realtimeEvent := &dto.RealtimeEvent{}
				if err = common.Unmarshal(message, realtimeEvent); err != nil {
					reportTransportErr(fmt.Errorf("error unmarshalling message: %v", err))
					return
				}

				if realtimeEvent.Type == "" {
					// 百炼等非 OpenAI 协议 JSON（无顶层 type）：校验 run-task 模型并原样透传。
					dashScopeEnv := &dashScopeEnvelope{}
					if unmarshalErr := common.Unmarshal(message, dashScopeEnv); unmarshalErr != nil {
						if gjson.GetBytes(message, "header.action").Str == "run-task" {
							recordFatalError(types.NewErrorWithStatusCode(
								fmt.Errorf("invalid run-task payload: %v", unmarshalErr),
								types.ErrorCodeInvalidRequest,
								http.StatusBadRequest,
								types.ErrOptionWithSkipRetry(),
								types.ErrOptionWithNoRecordErrorLog(),
							), true)
							return
						}
					} else if dashScopeEnv.Header != nil && dashScopeEnv.Header.Action == "run-task" {
						rewritten, apiErr := validateAndRewriteDashScopeRunTask(info, message, dashScopeEnv)
						if apiErr != nil {
							recordFatalError(apiErr, true)
							return
						}
						message = rewritten
						var params *dashScopeAudioParameters
						if dashScopeEnv.Payload != nil {
							params = dashScopeEnv.Payload.Parameters
						}
						stateMu.Lock()
						dashScope.startTask(dashScopeEnv.Header.TaskID, params)
						stateMu.Unlock()
					}
				} else {
					if plugins != nil {
						patched, dropped := plugins.ClientEvent(realtimeEvent.Type, message)
						if dropped {
							continue
						}
						if patched != nil {
							message, realtimeEvent = patched, &dto.RealtimeEvent{}
							if err = common.Unmarshal(message, realtimeEvent); err != nil {
								reportTransportErr(fmt.Errorf("error unmarshalling message: %v", err))
								return
							}
						}
					}

					if realtimeEvent.Type == dto.RealtimeEventTypeSessionUpdate && realtimeEvent.Session != nil {
						stateMu.Lock()
						if realtimeEvent.Session.Tools != nil {
							info.RealtimeTools = realtimeEvent.Session.Tools
						}
						info.InputAudioFormat = common.GetStringIfEmpty(realtimeEvent.Session.InputAudioFormat, info.InputAudioFormat)
						info.OutputAudioFormat = common.GetStringIfEmpty(realtimeEvent.Session.OutputAudioFormat, info.OutputAudioFormat)
						stateMu.Unlock()
					}

					countInfo := snapshotTokenCountInfo()
					textToken, audioToken, countErr := service.CountTokenRealtime(countInfo, *realtimeEvent, info.UpstreamModelName)
					if countErr != nil {
						reportTransportErr(fmt.Errorf("error counting text token: %v", countErr))
						return
					}
					logger.LogInfo(c, common.LogText("type: %s, textToken: %d, audioToken: %d", realtimeEvent.Type, textToken, audioToken))
					stateMu.Lock()
					localUsage.TotalTokens += textToken + audioToken
					localUsage.InputTokens += textToken + audioToken
					localUsage.InputTokenDetails.TextTokens += textToken
					localUsage.InputTokenDetails.AudioTokens += audioToken
					stateMu.Unlock()
				}

				if err = writeTarget(messageType, message); err != nil {
					reportTransportErr(fmt.Errorf("error writing to target: %v", err))
					return
				}
			}
		}
	})

	gopool.Go(func() {
		defer wg.Done()
		defer close(targetDone)
		defer func() {
			if r := recover(); r != nil {
				reportTransportErr(fmt.Errorf("panic in target reader: %v", r))
			}
		}()
		for {
			select {
			case <-c.Done():
				return
			default:
				messageType, message, err := targetConn.ReadMessage()
				if err != nil {
					if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
						reportTransportErr(fmt.Errorf("error reading from target: %v", err))
					}
					return
				}
				info.SetFirstResponseTime()

				if messageType == websocket.BinaryMessage {
					if err = writeClient(websocket.BinaryMessage, message); err != nil {
						reportTransportErr(fmt.Errorf("error writing binary message to client: %v", err))
						return
					}
					continue
				}

				realtimeEvent := &dto.RealtimeEvent{}
				if err = common.Unmarshal(message, realtimeEvent); err != nil {
					reportTransportErr(fmt.Errorf("error unmarshalling message: %v", err))
					return
				}

				// quota 为本轮 response.done 新增计费配额（供 requestplugin 上报钩子使用）。
				quota := 0
				if realtimeEvent.Type == "" {
					dashScopeEnv := &dashScopeEnvelope{}
					if common.Unmarshal(message, dashScopeEnv) == nil && dashScopeEnv.Header != nil {
						var durationPtr *float64
						if dashScopeEnv.Payload != nil && dashScopeEnv.Payload.Usage != nil {
							durationPtr = dashScopeEnv.Payload.Usage.Duration
						}
						switch dashScopeEnv.Header.Event {
						case "result-generated":
							if durationPtr != nil {
								stateMu.Lock()
								updated := dashScope.recordDuration(dashScopeEnv.Header.TaskID, *durationPtr)
								stateMu.Unlock()
								if updated {
									if apiErr := reserveDashScopeIfNeeded(0); apiErr != nil {
										recordFatalError(apiErr, false)
										return
									}
								}
							}
						case "task-finished", "task-failed":
							stateMu.Lock()
							dashScope.finishTask(dashScopeEnv.Header.TaskID, durationPtr)
							stateMu.Unlock()
							// 末帧上报的最终时长可能高于此前字节估算，折叠后必须执行累计额度检查，
							// 防止余额不足的连接保活继续发起下一个任务。
							if apiErr := reserveDashScopeIfNeeded(0); apiErr != nil {
								recordFatalError(apiErr, false)
								return
							}
						}
					}
				} else if realtimeEvent.Type == dto.RealtimeEventTypeResponseDone {
					var realtimeUsage *dto.RealtimeUsage
					if realtimeEvent.Response != nil {
						realtimeUsage = realtimeEvent.Response.Usage
					}
					var snapshot dto.RealtimeUsage
					if realtimeUsage != nil {
						stateMu.Lock()
						addRealtimeUsage(sumUsage, realtimeUsage)
						localUsage = &dto.RealtimeUsage{}
						snapshot = buildCumulativeUsageLocked(dashScope.estimatedReserveDuration(0), false)
						stateMu.Unlock()
					} else {
						countInfo := snapshotTokenCountInfo()
						textToken, audioToken, countErr := service.CountTokenRealtime(countInfo, *realtimeEvent, info.UpstreamModelName)
						if countErr != nil {
							reportTransportErr(fmt.Errorf("error counting text token: %v", countErr))
							return
						}
						logger.LogInfo(c, common.LogText("type: %s, textToken: %d, audioToken: %d", realtimeEvent.Type, textToken, audioToken))
						stateMu.Lock()
						info.IsFirstRequest = false
						localUsage.TotalTokens += textToken + audioToken
						localUsage.InputTokens += textToken + audioToken
						localUsage.InputTokenDetails.TextTokens += textToken
						localUsage.InputTokenDetails.AudioTokens += audioToken
						addRealtimeUsage(sumUsage, localUsage)
						localUsage = &dto.RealtimeUsage{}
						snapshot = buildCumulativeUsageLocked(dashScope.estimatedReserveDuration(0), false)
						stateMu.Unlock()
					}
					var reserveErr *types.NewAPIError
					quota, reserveErr = reserveCumulativeQuota(snapshot)
					if reserveErr != nil {
						recordFatalError(reserveErr, false)
						return
					}
					logger.LogInfo(c, common.LogText("realtime streaming sumUsage: %v", &snapshot))
				} else if realtimeEvent.Type == dto.RealtimeEventTypeSessionUpdated || realtimeEvent.Type == dto.RealtimeEventTypeSessionCreated {
					if realtimeEvent.Session != nil {
						stateMu.Lock()
						info.InputAudioFormat = common.GetStringIfEmpty(realtimeEvent.Session.InputAudioFormat, info.InputAudioFormat)
						info.OutputAudioFormat = common.GetStringIfEmpty(realtimeEvent.Session.OutputAudioFormat, info.OutputAudioFormat)
						stateMu.Unlock()
					}
				} else {
					countInfo := snapshotTokenCountInfo()
					textToken, audioToken, countErr := service.CountTokenRealtime(countInfo, *realtimeEvent, info.UpstreamModelName)
					if countErr != nil {
						reportTransportErr(fmt.Errorf("error counting text token: %v", countErr))
						return
					}
					logger.LogInfo(c, common.LogText("type: %s, textToken: %d, audioToken: %d", realtimeEvent.Type, textToken, audioToken))
					stateMu.Lock()
					localUsage.TotalTokens += textToken + audioToken
					localUsage.OutputTokens += textToken + audioToken
					localUsage.OutputTokenDetails.TextTokens += textToken
					localUsage.OutputTokenDetails.AudioTokens += audioToken
					stateMu.Unlock()
				}

				if plugins != nil {
					var responseUsage *dto.RealtimeUsage
					if realtimeEvent.Response != nil {
						responseUsage = realtimeEvent.Response.Usage
					}
					plugins.ServerEvent(realtimeEvent.Type, message, responseUsage, quota)
				} else if err = writeClient(messageType, message); err != nil {
					reportTransportErr(fmt.Errorf("error writing to client: %v", err))
					return
				}
			}
		}
	})

	targetClosedFirst := false
	select {
	case <-clientDone:
	case <-targetDone:
		targetClosedFirst = true
	case err := <-errChan:
		logger.LogError(c, common.LogText("realtime error: %s", err.Error()))
	case <-c.Done():
	}

	stateMu.Lock()
	apiErr := fatalAPIErr
	fromClient := fatalFromClient
	hasAccruedUsage := sumUsage.TotalTokens > 0 || sumUsage.InputTokens > 0 || sumUsage.OutputTokens > 0 ||
		localUsage.TotalTokens > 0 || localUsage.InputTokens > 0 || localUsage.OutputTokens > 0 ||
		dashScope.hasActivity()
	stateMu.Unlock()

	// Path 1：零用量且由客户端读协程自身触发的前置拒绝（如首帧 run-task 模型不匹配或首包转发前余额不足），
	// 此时 clientReader 已自行退出，仅关闭上游即可令 wg.Wait() 立即返回，保留 clientConn 交由 controller.Relay 回传 WssError。
	// 若错误由上游读协程触发（fromClient == false），必须走 Path 2 双向关闭以解除 clientReader 的 ReadMessage 阻塞。
	if apiErr != nil && !hasAccruedUsage && fromClient {
		closeTargetOnly()
		wg.Wait()
		return apiErr, nil
	}

	// Path 2：会话中途触发余额不足或模型校验失败，先带短超时回传可读错误帧，再强制关连并结算已消费用量。
	if apiErr != nil {
		logger.LogError(c, common.LogText("realtime fatal error after usage accrued: %s", apiErr.Error()))
		openAIErr := apiErr.ToOpenAIError(common.UpstreamAddresses(c)...)
		errEvent := &dto.RealtimeEvent{
			Type:    dto.RealtimeEventTypeError,
			EventId: helper.GetLocalRealtimeID(c),
			Error:   &openAIErr,
		}
		if payload, marshalErr := common.Marshal(errEvent); marshalErr == nil {
			_ = writeClientWithTimeout(websocket.TextMessage, payload, realtimeWSErrorWriteTimeout)
		}
		closeReason := string(apiErr.GetErrorCode())
		if len(closeReason) > 100 {
			closeReason = closeReason[:100]
		}
		closeSockets(websocket.ClosePolicyViolation, closeReason)
		wg.Wait()
	} else {
		// Path 3：正常关闭 / 对端断连 / 请求取消。
		if targetClosedFirst {
			closeSockets(websocket.CloseNormalClosure, "")
		} else {
			closeSockets(0, "")
		}
		wg.Wait()
	}

	// 双协程均已退出，此处无并发写，安全汇总最终计费用量交由 WssHelper -> PostWssConsumeQuota 单次结算。
	if localUsage.TotalTokens > 0 {
		addRealtimeUsage(sumUsage, localUsage)
	}
	finalUsage := buildCumulativeUsageLocked(dashScope.finalDuration(), true)
	return nil, &finalUsage
}
