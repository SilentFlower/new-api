package openai

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var testRealtimeUpgrader = websocket.Upgrader{
	CheckOrigin: func(*http.Request) bool { return true },
}

func newRealtimeTestHarness(
	t *testing.T,
	info *relaycommon.RelayInfo,
	upstreamHandler func(t *testing.T, conn *websocket.Conn),
) (clientConn *websocket.Conn, resultCh chan struct {
	err   *types.NewAPIError
	usage *dto.RealtimeUsage
}, ctx *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	upstreamDone := make(chan struct{})
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := testRealtimeUpgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upstream upgrade failed: %v", err)
			return
		}
		defer func() {
			_ = conn.Close()
			close(upstreamDone)
		}()
		upstreamHandler(t, conn)
	}))
	t.Cleanup(func() {
		upstreamSrv.Close()
		select {
		case <-upstreamDone:
		case <-time.After(3 * time.Second):
		}
	})

	resultCh = make(chan struct {
		err   *types.NewAPIError
		usage *dto.RealtimeUsage
	}, 1)
	ctxReady := make(chan *gin.Context, 1)

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientSide, err := testRealtimeUpgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("proxy upgrade failed: %v", err)
			return
		}
		defer clientSide.Close()

		upstreamURL := "ws" + strings.TrimPrefix(upstreamSrv.URL, "http")
		targetSide, _, err := websocket.DefaultDialer.Dial(upstreamURL, nil)
		if err != nil {
			t.Errorf("dial upstream failed: %v", err)
			return
		}
		defer targetSide.Close()

		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ginCtx.Request = r
		ginCtx.Set(common.RequestIdKey, "rt-test-req")
		info.ClientWs = clientSide
		info.TargetWs = targetSide
		ctxReady <- ginCtx

		apiErr, usage := OpenaiRealtimeHandler(ginCtx, info)
		resultCh <- struct {
			err   *types.NewAPIError
			usage *dto.RealtimeUsage
		}{err: apiErr, usage: usage}
	}))
	t.Cleanup(proxySrv.Close)

	clientURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(clientURL, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientConn.Close() })

	ctx = <-ctxReady
	return clientConn, resultCh, ctx
}

func setupRealtimeTestBillingDB(t *testing.T, userQuota, tokenQuota int, modelName, tieredExpr string) (*relaycommon.RelayInfo, *gin.Context, *gorm.DB, *gorm.DB, int, int) {
	t.Helper()
	require.NoError(t, i18n.Init())
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	logDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	logSQL, err := logDB.DB()
	require.NoError(t, err)
	logSQL.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, logSQL.Close()) })

	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldRedis, oldBatch, oldLogConsume := common.RedisEnabled, common.BatchUpdateEnabled, common.LogConsumeEnabled
	oldTrustQuotaUSD := operation_setting.GetQuotaSetting().TrustQuotaUSD

	model.DB, model.LOG_DB = db, logDB
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled = false
	common.BatchUpdateEnabled = false
	common.LogConsumeEnabled = true
	operation_setting.GetQuotaSetting().TrustQuotaUSD = 0

	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RedisEnabled = oldRedis
		common.BatchUpdateEnabled = oldBatch
		common.LogConsumeEnabled = oldLogConsume
		operation_setting.GetQuotaSetting().TrustQuotaUSD = oldTrustQuotaUSD
	})

	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}))
	require.NoError(t, logDB.AutoMigrate(&model.Log{}))

	user := model.User{Username: "rt_billing_user", Quota: userQuota, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{UserId: user.Id, Key: "rt-billing-token", Name: "rt-tok", RemainQuota: tokenQuota, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	ch := model.Channel{Name: "rt-ch", Key: "k", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&ch).Error)

	billingCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	billingCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime?model="+modelName, nil)
	billingCtx.Set(common.RequestIdKey, "rt-billing-req")
	billingCtx.Set("token_name", token.Name)

	info := &relaycommon.RelayInfo{
		RequestId:         "rt-billing-req",
		UserId:            user.Id,
		TokenId:           token.Id,
		TokenKey:          token.Key,
		ChannelMeta:       &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: modelName},
		OriginModelName:   modelName,
		UsingGroup:        "default",
		UserGroup:         "default",
		UserSetting:       dto.UserSetting{BillingPreference: "wallet_only"},
		StartTime:         time.Now(),
		IsStream:          true,
		RelayMode:         relayconstant.RelayModeRealtime,
		RelayFormat:       types.RelayFormatOpenAIRealtime,
		InputAudioFormat:  "pcm16",
		OutputAudioFormat: "pcm16",
		IsFirstRequest:    true,
		PriceData: hosttypes.PriceData{
			GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
	}
	if tieredExpr != "" {
		info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   tieredExpr,
			ExprHash:     billingexpr.ExprHashString(tieredExpr),
			QuotaPerUnit: common.QuotaPerUnit,
			GroupRatio:   1,
		}
	}
	require.Nil(t, service.PreConsumeBilling(billingCtx, 0, info))
	return info, billingCtx, db, logDB, user.Id, token.Id
}

func TestOpenaiRealtimeHandlerDashScopeBinaryAndDurationBilling(t *testing.T) {
	info, billingCtx, db, logDB, userID, tokenID := setupRealtimeTestBillingDB(
		t, 100_000, 100_000, "qwen-audio-4-asr-streaming", `tier("原价", p * 2.054795)`,
	)

	pcmChunk := bytes.Repeat([]byte{0x12, 0x34}, 1600) // 3200 字节 = 100ms 16kHz PCM
	serverBinReply := []byte{0xde, 0xad, 0xbe, 0xef}
	var receivedBinaryCount atomic.Int64

	clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
		msgType, data, err := up.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, websocket.TextMessage, msgType)
		assert.Contains(t, string(data), `"action":"run-task"`)

		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-started","task_id":"task-1"},"payload":{}}`)))

		for range 5 {
			mt, bin, err := up.ReadMessage()
			require.NoError(t, err)
			assert.Equal(t, websocket.BinaryMessage, mt)
			assert.Equal(t, pcmChunk, bin)
			receivedBinaryCount.Add(1)
		}
		// 对称测试：上游也返回一包二进制帧，应原样按 BinaryMessage 转给客户端。
		require.NoError(t, up.WriteMessage(websocket.BinaryMessage, serverBinReply))
		// 累计 duration：缺失 -> 2 -> 4 -> task-finished 4，最终必须取 4 秒而非相加为 10 秒。
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"result-generated","task_id":"task-1"},"payload":{"output":{"sentence":{"text":"你好"}}}}`)))
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"result-generated","task_id":"task-1"},"payload":{"usage":{"duration":2}}}`)))
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"result-generated","task_id":"task-1"},"payload":{"usage":{"duration":4}}}`)))

		mt, finishMsg, err := up.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, websocket.TextMessage, mt)
		assert.Contains(t, string(finishMsg), `"action":"finish-task"`)

		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-finished","task_id":"task-1"},"payload":{"usage":{"duration":4}}}`)))
	})

	runTask := `{"header":{"action":"run-task","task_id":"task-1","streaming":"duplex"},"payload":{"model":"qwen-audio-4-asr-streaming","parameters":{"format":"pcm","sample_rate":16000}}}`
	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(runTask)))

	mt, msg, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	assert.Contains(t, string(msg), `"task-started"`)

	for range 5 {
		require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, pcmChunk))
	}

	mt, binBack, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.BinaryMessage, mt)
	assert.Equal(t, serverBinReply, binBack)

	for range 3 {
		mt, _, err = clientConn.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, websocket.TextMessage, mt)
	}

	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"finish-task","task_id":"task-1","streaming":"duplex"},"payload":{"input":{}}}`)))
	mt, doneMsg, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	assert.Contains(t, string(doneMsg), `"task-finished"`)

	require.NoError(t, clientConn.Close())

	res := <-resultCh
	require.Nil(t, res.err)
	require.NotNil(t, res.usage)
	assert.Equal(t, int64(5), receivedBinaryCount.Load())
	// 4 秒 -> ceil(4)/60*1000 = 66.666 -> 67 tokens
	assert.Equal(t, 67, res.usage.InputTokens)
	assert.Equal(t, 67, res.usage.TotalTokens)
	assert.Equal(t, 67, res.usage.InputTokenDetails.AudioTokens)

	// 终态结算：67 * 2.054795 * 0.5 = 68.8356 -> 69 quota，用户/令牌/日志三处严格扣一次。
	service.PostWssConsumeQuota(billingCtx, info, info.UpstreamModelName, res.usage, nil)
	var gotUser model.User
	require.NoError(t, db.First(&gotUser, userID).Error)
	var gotToken model.Token
	require.NoError(t, db.First(&gotToken, tokenID).Error)
	var gotLog model.Log
	require.NoError(t, logDB.Where("user_id = ?", userID).Take(&gotLog).Error)

	assert.Equal(t, 69, gotLog.Quota)
	assert.Equal(t, 100_000-69, gotUser.Quota)
	assert.Equal(t, 69, gotUser.UsedQuota)
	assert.Equal(t, 100_000-69, gotToken.RemainQuota)
	assert.Equal(t, 69, gotToken.UsedQuota)
}

func TestOpenaiRealtimeHandlerRunTaskModelValidationAndMapping(t *testing.T) {
	t.Run("mapped model rewrites payload.model before forwarding", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			OriginModelName: "asr-alias",
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "qwen-audio-4-asr-streaming", IsModelMapped: true},
			PriceData:       hosttypes.PriceData{FreeModel: true},
		}
		receivedModel := make(chan string, 1)
		clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
			_, data, err := up.ReadMessage()
			require.NoError(t, err)
			var env dashScopeEnvelope
			require.NoError(t, common.Unmarshal(data, &env))
			receivedModel <- env.Payload.Model
			require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-finished","task_id":"t1"},"payload":{"usage":{"duration":2}}}`)))
		})

		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"asr-alias","parameters":{"format":"pcm","sample_rate":16000}}}`)))
		_, _, err := clientConn.ReadMessage()
		require.NoError(t, err)
		require.NoError(t, clientConn.Close())

		assert.Equal(t, "qwen-audio-4-asr-streaming", <-receivedModel)
		res := <-resultCh
		require.Nil(t, res.err)
		assert.Equal(t, 33, res.usage.TotalTokens)
	})

	t.Run("first frame model mismatch rejects with non-retryable 400 and forwards nothing", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			OriginModelName: "cheap-asr",
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "cheap-asr"},
			PriceData:       hosttypes.PriceData{FreeModel: true},
		}
		var upstreamGotFrame atomic.Bool
		clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
			if _, _, err := up.ReadMessage(); err == nil {
				upstreamGotFrame.Store(true)
			}
		})

		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"expensive-asr"}}`)))
		res := <-resultCh
		require.NotNil(t, res.err)
		assert.Equal(t, http.StatusBadRequest, res.err.StatusCode)
		assert.Equal(t, types.ErrorCodeInvalidRequest, res.err.GetErrorCode())
		assert.True(t, types.IsSkipRetryError(res.err))
		assert.False(t, upstreamGotFrame.Load())
	})

	t.Run("non-string payload.model in run-task is rejected", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			OriginModelName: "qwen-audio-4-asr-streaming",
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "qwen-audio-4-asr-streaming"},
			PriceData:       hosttypes.PriceData{FreeModel: true},
		}
		clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
			_, _, _ = up.ReadMessage()
		})

		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":123}}`)))
		res := <-resultCh
		require.NotNil(t, res.err)
		assert.Equal(t, http.StatusBadRequest, res.err.StatusCode)
	})

	t.Run("second task mismatch keeps first task usage and sends error event", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			OriginModelName: "qwen-audio-4-asr-streaming",
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "qwen-audio-4-asr-streaming"},
			PriceData:       hosttypes.PriceData{FreeModel: true},
		}
		clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
			_, _, err := up.ReadMessage()
			require.NoError(t, err)
			require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-finished","task_id":"t1"},"payload":{"usage":{"duration":2}}}`)))
			_, _, _ = up.ReadMessage()
		})

		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming"}}`)))
		_, _, err := clientConn.ReadMessage()
		require.NoError(t, err)

		// 第 2 个任务传错模型 -> 客户端收到可读错误帧并断开，但第 1 个任务 2s（33 tokens）保留结算。
		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t2"},"payload":{"model":"other-model"}}`)))
		mt, errMsg, err := clientConn.ReadMessage()
		require.NoError(t, err)
		assert.Equal(t, websocket.TextMessage, mt)
		var errEvent dto.RealtimeEvent
		require.NoError(t, common.Unmarshal(errMsg, &errEvent))
		assert.Equal(t, dto.RealtimeEventTypeError, errEvent.Type)
		require.NotNil(t, errEvent.Error)
		assert.Contains(t, errEvent.Error.Message, "does not match")

		res := <-resultCh
		require.Nil(t, res.err)
		require.NotNil(t, res.usage)
		assert.Equal(t, 33, res.usage.TotalTokens)
	})
}

func TestOpenaiRealtimeHandlerClientDisconnectFallback(t *testing.T) {
	t.Run("disconnect after result-generated uses last reported duration", func(t *testing.T) {
		info := &relaycommon.RelayInfo{
			OriginModelName: "qwen-audio-4-asr-streaming",
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "qwen-audio-4-asr-streaming"},
			PriceData:       hosttypes.PriceData{FreeModel: true},
		}
		clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
			_, _, err := up.ReadMessage()
			require.NoError(t, err)
			require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"result-generated","task_id":"t1"},"payload":{"usage":{"duration":3}}}`)))
			_, _, _ = up.ReadMessage()
		})

		require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming"}}`)))
		_, _, err := clientConn.ReadMessage()
		require.NoError(t, err)
		require.NoError(t, clientConn.Close())

		res := <-resultCh
		require.Nil(t, res.err)
		// 3s -> 50 tokens
		assert.Equal(t, 50, res.usage.TotalTokens)
	})

	t.Run("disconnect without duration falls back to forwarded bytes 16kHz and 8kHz", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			sampleRate int
			bytesSent  int
			wantTokens int
		}{
			{name: "16kHz 1.5s rounds up to 2s", sampleRate: 16000, bytesSent: 48000, wantTokens: 33},
			{name: "8kHz 2.0s equals 2s", sampleRate: 8000, bytesSent: 32000, wantTokens: 33},
		} {
			t.Run(tc.name, func(t *testing.T) {
				info := &relaycommon.RelayInfo{
					OriginModelName: "qwen-audio-4-asr-streaming",
					ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "qwen-audio-4-asr-streaming"},
					PriceData:       hosttypes.PriceData{FreeModel: true},
				}
				received := make(chan struct{})
				clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
					_, _, err := up.ReadMessage()
					require.NoError(t, err)
					_, _, err = up.ReadMessage()
					require.NoError(t, err)
					close(received)
					_, _, _ = up.ReadMessage()
				})

				runTask := `{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming","parameters":{"format":"pcm","sample_rate":16000}}}`
				if tc.sampleRate == 8000 {
					runTask = `{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming","parameters":{"format":"pcm","sample_rate":8000}}}`
				}
				require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(runTask)))
				require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, make([]byte, tc.bytesSent)))
				<-received
				require.NoError(t, clientConn.Close())

				res := <-resultCh
				require.Nil(t, res.err)
				assert.Equal(t, tc.wantTokens, res.usage.TotalTokens)
			})
		}
	})
}

func TestOpenaiRealtimeHandlerMidStreamInsufficientQuota(t *testing.T) {
	// 2 秒（33 tokens）约 34 quota，3 秒（50 tokens）约 51 quota；用户初始 40 quota，应在进入第 3 秒前被断开。
	info, billingCtx, db, logDB, userID, tokenID := setupRealtimeTestBillingDB(
		t, 40, 40, "qwen-audio-4-asr-streaming", `tier("原价", p * 2.054795)`,
	)

	var forwardedBytes atomic.Int64
	upstreamDone := make(chan struct{})
	clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
		defer close(upstreamDone)
		for {
			mt, data, err := up.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				_ = up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-started","task_id":"t1"},"payload":{}}`))
			} else if mt == websocket.BinaryMessage {
				forwardedBytes.Add(int64(len(data)))
			}
		}
	})

	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming","parameters":{"format":"pcm","sample_rate":16000}}}`)))
	_, _, err := clientConn.ReadMessage()
	require.NoError(t, err)

	// 发送 2 个 32000 字节块（满 2 秒，34 quota <= 40）后，第 3 个块进入第 3 秒（51 quota > 40）应被拒发并断开。
	chunk1s := make([]byte, 32000)
	require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, chunk1s))
	require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, chunk1s))
	_ = clientConn.WriteMessage(websocket.BinaryMessage, chunk1s)

	require.NoError(t, clientConn.SetReadDeadline(time.Now().Add(3*time.Second)))
	mt, errFrame, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	var evt dto.RealtimeEvent
	require.NoError(t, common.Unmarshal(errFrame, &evt))
	assert.Equal(t, dto.RealtimeEventTypeError, evt.Type)
	require.NotNil(t, evt.Error)
	assert.NotEmpty(t, evt.Error.Message)

	res := <-resultCh
	<-upstreamDone
	require.Nil(t, res.err)
	require.NotNil(t, res.usage)
	assert.Equal(t, int64(64000), forwardedBytes.Load(), "chunk exceeding balance must not be forwarded upstream")
	assert.Equal(t, 33, res.usage.TotalTokens)

	service.PostWssConsumeQuota(billingCtx, info, info.UpstreamModelName, res.usage, nil)
	var gotUser model.User
	require.NoError(t, db.First(&gotUser, userID).Error)
	var gotToken model.Token
	require.NoError(t, db.First(&gotToken, tokenID).Error)
	var gotLog model.Log
	require.NoError(t, logDB.Where("user_id = ?", userID).Take(&gotLog).Error)

	// 33 * 2.054795 * 0.5 = 33.904 -> 34 quota
	assert.Equal(t, 34, gotLog.Quota)
	assert.Equal(t, 40-34, gotUser.Quota)
	assert.Equal(t, 40-34, gotToken.RemainQuota)
}

func TestOpenaiRealtimeHandlerOpenAIRegressionAndBailianPluralDetails(t *testing.T) {
	info, billingCtx, db, logDB, userID, tokenID := setupRealtimeTestBillingDB(
		t, 100_000, 100_000, "qwen3.8-omni-flash-realtime", "",
	)
	info.PriceData.ModelRatio = 0.10274

	clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
		_, _, err := up.ReadMessage()
		require.NoError(t, err)
		// 空 response 的 response.done 不得 panic。
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.done"}`)))
		// 百炼复数键名 input_tokens_details / output_tokens_details 必须完整解析并只扣一次。
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{
			"type":"response.done",
			"response":{
				"usage":{
					"total_tokens":27,
					"input_tokens":25,
					"output_tokens":2,
					"input_tokens_details":{"text_tokens":25},
					"output_tokens_details":{"text_tokens":2}
				}
			}
		}`)))
	})

	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"input_audio_format":"pcm","output_audio_format":"pcm24"}}`)))
	for range 2 {
		_, _, err := clientConn.ReadMessage()
		require.NoError(t, err)
	}
	require.NoError(t, clientConn.Close())

	res := <-resultCh
	require.Nil(t, res.err)
	require.NotNil(t, res.usage)
	assert.Equal(t, "pcm", info.InputAudioFormat)
	assert.Equal(t, "pcm24", info.OutputAudioFormat)
	assert.Equal(t, 27, res.usage.TotalTokens)
	assert.Equal(t, 25, res.usage.InputTokenDetails.TextTokens)
	assert.Equal(t, 2, res.usage.OutputTokenDetails.TextTokens)

	service.PostWssConsumeQuota(billingCtx, info, info.UpstreamModelName, res.usage, nil)
	var gotUser model.User
	require.NoError(t, db.First(&gotUser, userID).Error)
	var gotToken model.Token
	require.NoError(t, db.First(&gotToken, tokenID).Error)
	var gotLog model.Log
	require.NoError(t, logDB.Where("user_id = ?", userID).Take(&gotLog).Error)

	assert.Equal(t, gotLog.Quota, 100_000-gotUser.Quota)
	assert.Equal(t, gotLog.Quota, 100_000-gotToken.RemainQuota)
	assert.Greater(t, gotLog.Quota, 1, "plural token details must be parsed instead of clamping to 1")
}

func TestOpenaiRealtimeHandlerTaskFinishedExceedsQuotaClosesConnection(t *testing.T) {
	// 用户仅有 30 quota：发送 0.1s 音频（1s 向上取整约 17 quota <= 30），
	// 但上游 task-finished 返回 4s（67 tokens -> 69 quota > 30）且连接保活。
	// 必须立即触发额度不足错误帧并关闭连接，阻止复用连接发起第 2 个任务。
	info, _, _, _, _, _ := setupRealtimeTestBillingDB(
		t, 30, 30, "qwen-audio-4-asr-streaming", `tier("原价", p * 2.054795)`,
	)

	clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
		_, _, err := up.ReadMessage()
		require.NoError(t, err)
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-started","task_id":"t1"},"payload":{}}`)))
		_, _, err = up.ReadMessage()
		require.NoError(t, err)
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-finished","task_id":"t1"},"payload":{"usage":{"duration":4}}}`)))
		// 保持上游连接打开，等待代理因余额不足主动关闭。
		_, _, _ = up.ReadMessage()
	})

	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"qwen-audio-4-asr-streaming","parameters":{"format":"pcm","sample_rate":16000}}}`)))
	_, _, err := clientConn.ReadMessage()
	require.NoError(t, err)
	require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, make([]byte, 3200)))

	require.NoError(t, clientConn.SetReadDeadline(time.Now().Add(3*time.Second)))
	mt, errFrame, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	var evt dto.RealtimeEvent
	require.NoError(t, common.Unmarshal(errFrame, &evt))
	assert.Equal(t, dto.RealtimeEventTypeError, evt.Type)
	require.NotNil(t, evt.Error)
	assert.NotEmpty(t, evt.Error.Message)

	res := <-resultCh
	require.Nil(t, res.err)
	require.NotNil(t, res.usage)
	assert.Equal(t, 67, res.usage.TotalTokens)
}

func TestOpenaiRealtimeHandlerResponseDoneWithoutTotalTokensExceedsQuotaNoHang(t *testing.T) {
	// 首轮 response.done 仅返回 input_tokens / output_tokens（省略 total_tokens），
	// 且费用超过剩余额度（余额 1，费用约 30）；客户端被动等待响应不得挂起，必须迅速收到错误帧并结算。
	info, _, _, _, _, _ := setupRealtimeTestBillingDB(
		t, 1, 1, "qwen3.8-omni-flash-realtime", "",
	)
	info.PriceData.ModelRatio = 1.0

	clientConn, resultCh, _ := newRealtimeTestHarness(t, info, func(t *testing.T, up *websocket.Conn) {
		require.NoError(t, up.WriteMessage(websocket.TextMessage, []byte(`{
			"type":"response.done",
			"response":{
				"usage":{
					"input_tokens":25,
					"output_tokens":5,
					"input_tokens_details":{"text_tokens":25},
					"output_tokens_details":{"text_tokens":5}
				}
			}
		}`)))
		_, _, _ = up.ReadMessage()
	})

	require.NoError(t, clientConn.SetReadDeadline(time.Now().Add(3*time.Second)))
	mt, errFrame, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Equal(t, websocket.TextMessage, mt)
	var evt dto.RealtimeEvent
	require.NoError(t, common.Unmarshal(errFrame, &evt))
	assert.Equal(t, dto.RealtimeEventTypeError, evt.Type)
	require.NotNil(t, evt.Error)

	select {
	case res := <-resultCh:
		require.Nil(t, res.err)
		require.NotNil(t, res.usage)
		assert.Equal(t, 30, res.usage.TotalTokens)
	case <-time.After(3 * time.Second):
		t.Fatal("OpenaiRealtimeHandler hung instead of closing client reader")
	}
}
