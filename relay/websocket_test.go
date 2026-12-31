package relay

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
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

func TestWssHelperPreservesChannelModelMappingAndSettlesOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)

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

	user := model.User{Username: "wss_map_user", Quota: 100_000, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{UserId: user.Id, Key: "wss-map-key", Name: "map-tok", RemainQuota: 100_000, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	ch := model.Channel{Name: "adv-custom-asr", Type: constant.ChannelTypeAdvancedCustom, Key: "sk-upstream", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&ch).Error)

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	upstreamModelCh := make(chan string, 1)
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			t.Errorf("upstream upgrade failed: %v", upgradeErr)
			return
		}
		defer conn.Close()

		_, msg, readErr := conn.ReadMessage()
		if readErr != nil {
			t.Errorf("upstream read run-task failed: %v", readErr)
			return
		}
		var env struct {
			Payload struct {
				Model string `json:"model"`
			} `json:"payload"`
		}
		require.NoError(t, common.Unmarshal(msg, &env))
		upstreamModelCh <- env.Payload.Model

		require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-started","task_id":"t1"},"payload":{}}`)))
		mt, pcm, readErr := conn.ReadMessage()
		require.NoError(t, readErr)
		assert.Equal(t, websocket.BinaryMessage, mt)
		assert.Len(t, pcm, 3200)
		require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"event":"task-finished","task_id":"t1"},"payload":{"usage":{"duration":4}}}`)))
	}))
	t.Cleanup(upstreamSrv.Close)

	helperDone := make(chan *types.NewAPIError, 1)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientSide, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			t.Errorf("proxy upgrade failed: %v", upgradeErr)
			return
		}
		defer clientSide.Close()

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		c.Set(common.RequestIdKey, "wss-map-req")
		c.Set("token_name", token.Name)
		c.Set("model_mapping", `{"asr-alias":"qwen-audio-4-asr-streaming"}`)
		common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeAdvancedCustom)
		common.SetContextKey(c, constant.ContextKeyChannelId, ch.Id)
		common.SetContextKey(c, constant.ContextKeyChannelKey, ch.Key)
		common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstreamSrv.URL)
		common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{
			AdvancedCustom: &dto.AdvancedCustomConfig{
				Routes: []dto.AdvancedCustomRoute{
					{
						IncomingPath: "/v1/realtime",
						UpstreamPath: upstreamSrv.URL + "/api-ws/v1/inference",
						Converter:    relayconvert.ConverterNone,
					},
				},
			},
		})

		info := &relaycommon.RelayInfo{
			RequestId:       "wss-map-req",
			UserId:          user.Id,
			TokenId:         token.Id,
			TokenKey:        token.Key,
			OriginModelName: "asr-alias",
			RequestURLPath:  "/v1/realtime?model=asr-alias",
			UsingGroup:      "default",
			UserGroup:       "default",
			UserSetting:     dto.UserSetting{BillingPreference: "wallet_only"},
			StartTime:       time.Now(),
			ClientWs:        clientSide,
			RelayMode:       relayconstant.RelayModeRealtime,
			RelayFormat:     types.RelayFormatOpenAIRealtime,
			Request:         &dto.BaseRequest{},
			PriceData: hosttypes.PriceData{
				GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
			},
			TieredBillingSnapshot: &billingexpr.BillingSnapshot{
				BillingMode:  "tiered_expr",
				ExprString:   `tier("原价", p * 2.054795)`,
				ExprHash:     billingexpr.ExprHashString(`tier("原价", p * 2.054795)`),
				QuotaPerUnit: common.QuotaPerUnit,
				GroupRatio:   1,
			},
		}

		// 完整还原 controller.Relay 调用序：先 PrepareRequestForSelectedChannel，再预扣，再 WssHelper。
		require.Nil(t, PrepareRequestForSelectedChannel(c, info))
		require.Equal(t, "qwen-audio-4-asr-streaming", info.UpstreamModelName)
		require.True(t, info.IsModelMapped)
		require.Nil(t, service.PreConsumeBilling(c, 0, info))

		helperDone <- WssHelper(c, info)
	}))
	t.Cleanup(proxySrv.Close)

	clientURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/v1/realtime?model=asr-alias"
	clientConn, _, err := websocket.DefaultDialer.Dial(clientURL, nil)
	require.NoError(t, err)
	defer clientConn.Close()

	require.NoError(t, clientConn.WriteMessage(websocket.TextMessage, []byte(`{"header":{"action":"run-task","task_id":"t1"},"payload":{"model":"asr-alias","parameters":{"format":"pcm","sample_rate":16000}}}`)))
	_, started, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Contains(t, string(started), `"task-started"`)

	require.NoError(t, clientConn.WriteMessage(websocket.BinaryMessage, make([]byte, 3200)))
	_, finished, err := clientConn.ReadMessage()
	require.NoError(t, err)
	assert.Contains(t, string(finished), `"task-finished"`)
	require.NoError(t, clientConn.Close())

	require.Nil(t, <-helperDone)
	assert.Equal(t, "qwen-audio-4-asr-streaming", <-upstreamModelCh)

	var gotUser model.User
	require.NoError(t, db.First(&gotUser, user.Id).Error)
	var gotToken model.Token
	require.NoError(t, db.First(&gotToken, token.Id).Error)
	var gotLog model.Log
	require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&gotLog).Error)

	// 4s -> 67 tokens -> 69 quota，余额/令牌/日志严格扣一次。
	assert.Equal(t, 69, gotLog.Quota)
	assert.Equal(t, 100_000-69, gotUser.Quota)
	assert.Equal(t, 100_000-69, gotToken.RemainQuota)
}

func TestWssHelperRewritesHandshakeModelQueryOnOpenAIChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)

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

	user := model.User{Username: "wss_oai_map_user", AffCode: "aff-oai-map", Quota: 100_000, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{UserId: user.Id, Key: "wss-oai-map-key", Name: "oai-map", RemainQuota: 100_000, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	ch := model.Channel{Name: "openai-rt", Type: constant.ChannelTypeOpenAI, Key: "sk-upstream", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&ch).Error)

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	gotQueryModel := make(chan string, 1)
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQueryModel <- r.URL.Query().Get("model")
		conn, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			t.Errorf("upstream upgrade failed: %v", upgradeErr)
			return
		}
		defer conn.Close()
		_, _, _ = conn.ReadMessage()
	}))
	t.Cleanup(upstreamSrv.Close)

	helperDone := make(chan *types.NewAPIError, 1)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientSide, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			t.Errorf("proxy upgrade failed: %v", upgradeErr)
			return
		}
		defer clientSide.Close()

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		c.Set(common.RequestIdKey, "wss-oai-map-req")
		c.Set("token_name", token.Name)
		c.Set("model_mapping", `{"rt-alias":"qwen3.8-omni-flash-realtime"}`)
		common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
		common.SetContextKey(c, constant.ContextKeyChannelId, ch.Id)
		common.SetContextKey(c, constant.ContextKeyChannelKey, ch.Key)
		common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstreamSrv.URL)

		info := &relaycommon.RelayInfo{
			RequestId:       "wss-oai-map-req",
			UserId:          user.Id,
			TokenId:         token.Id,
			TokenKey:        token.Key,
			OriginModelName: "rt-alias",
			RequestURLPath:  "/v1/realtime?model=rt-alias&extra=1",
			UsingGroup:      "default",
			UserGroup:       "default",
			UserSetting:     dto.UserSetting{BillingPreference: "wallet_only"},
			StartTime:       time.Now(),
			ClientWs:        clientSide,
			RelayMode:       relayconstant.RelayModeRealtime,
			RelayFormat:     types.RelayFormatOpenAIRealtime,
			Request:         &dto.BaseRequest{},
			PriceData:       hosttypes.PriceData{FreeModel: true, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
		}

		require.Nil(t, PrepareRequestForSelectedChannel(c, info))
		helperDone <- WssHelper(c, info)
	}))
	t.Cleanup(proxySrv.Close)

	clientURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/v1/realtime?model=rt-alias&extra=1"
	clientConn, _, err := websocket.DefaultDialer.Dial(clientURL, nil)
	require.NoError(t, err)
	select {
	case gotModel := <-gotQueryModel:
		assert.Equal(t, "qwen3.8-omni-flash-realtime", gotModel)
	case apiErr := <-helperDone:
		t.Fatalf("WssHelper exited before upstream handshake: %v", apiErr)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upstream handshake model query")
	}
	require.NoError(t, clientConn.Close())
	require.Nil(t, <-helperDone)
}
