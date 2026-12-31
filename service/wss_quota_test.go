package service

import (
	"encoding/base64"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupWssQuotaTestDB(t *testing.T) (*gorm.DB, *gorm.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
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
	oldRedis := common.RedisEnabled
	oldBatch := common.BatchUpdateEnabled
	oldLogConsume := common.LogConsumeEnabled
	oldTrustQuotaUSD := operation_setting.GetQuotaSetting().TrustQuotaUSD

	model.DB, model.LOG_DB = db, logDB
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RedisEnabled = false
	common.BatchUpdateEnabled = false
	common.LogConsumeEnabled = true

	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RedisEnabled = oldRedis
		common.BatchUpdateEnabled = oldBatch
		common.LogConsumeEnabled = oldLogConsume
		operation_setting.GetQuotaSetting().TrustQuotaUSD = oldTrustQuotaUSD
	})

	require.NoError(t, db.AutoMigrate(
		&model.User{},
		&model.Token{},
		&model.Channel{},
		&model.SubscriptionPlan{},
		&model.UserSubscription{},
		&model.SubscriptionPreConsumeRecord{},
	))
	require.NoError(t, logDB.AutoMigrate(&model.Log{}))
	return db, logDB
}

func newWssQuotaTestContext(requestID, tokenName string) *gin.Context {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=test", nil)
	ctx.Set(common.RequestIdKey, requestID)
	ctx.Set("token_name", tokenName)
	return ctx
}

func makeWssTieredSnapshot(expr string, groupRatio float64) *billingexpr.BillingSnapshot {
	return &billingexpr.BillingSnapshot{
		BillingMode:  "tiered_expr",
		ExprString:   expr,
		ExprHash:     billingexpr.ExprHashString(expr),
		QuotaPerUnit: common.QuotaPerUnit,
		GroupRatio:   groupRatio,
	}
}

func TestParseAudioFormats(t *testing.T) {
	// 32000 字节：16kHz 16-bit 单声道恰为 1.0 秒；24kHz 16-bit 单声道为 2/3 秒；8kHz 8-bit 单声道为 4.0 秒。
	raw := make([]byte, 32000)
	encoded := base64.StdEncoding.EncodeToString(raw)

	tests := []struct {
		name   string
		format string
		want   float64
	}{
		{name: "bailian pcm 16kHz 16-bit", format: "pcm", want: 1.0},
		{name: "pcm with uppercase and spaces", format: "  PCM ", want: 1.0},
		{name: "openai pcm16 24kHz 16-bit", format: "pcm16", want: 32000.0 / 48000.0},
		{name: "bailian pcm24 24kHz 16-bit", format: "pcm24", want: 32000.0 / 48000.0},
		{name: "g711_ulaw 8kHz 8-bit", format: "g711_ulaw", want: 4.0},
		{name: "g711_alaw 8kHz 8-bit", format: "g711_alaw", want: 4.0},
		{name: "unknown default 8kHz 8-bit", format: "unknown", want: 4.0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAudio(encoded, tc.format)
			require.NoError(t, err)
			assert.InDelta(t, tc.want, got, 1e-9)
		})
	}
}

func TestConvertAudioDurationToTokensAndSaturation(t *testing.T) {
	assert.Equal(t, 0, ConvertAudioDurationToTokens(nil, 0))
	assert.Equal(t, 0, ConvertAudioDurationToTokens(nil, -5))
	assert.Equal(t, 0, ConvertAudioDurationToTokens(nil, math.NaN()))
	assert.Equal(t, 0, ConvertAudioDurationToTokens(nil, math.Inf(1)))
	assert.Equal(t, 33, ConvertAudioDurationToTokens(nil, 2.0))
	assert.Equal(t, 67, ConvertAudioDurationToTokens(nil, 3.83))
	assert.Equal(t, 1000, ConvertAudioDurationToTokens(nil, 60.0))

	info := &relaycommon.RelayInfo{}
	saturated := ConvertAudioDurationToTokens(info, 1e12)
	assert.Equal(t, common.MaxQuota, saturated)
	require.NotNil(t, info.QuotaClamp)
	assert.Equal(t, common.QuotaClampOverflow, info.QuotaClamp.Kind)
}

func TestWssBillingNoDoubleChargeAndTieredAudio(t *testing.T) {
	db, logDB := setupWssQuotaTestDB(t)

	// 预先为测试模型注册倍率映射，测试结束后恢复。
	const omniModel = "test-qwen38-omni-realtime"
	ratio_setting.UpdateCompletionRatioByJSONString(`{"test-qwen38-omni-realtime":3}`)
	ratio_setting.UpdateAudioRatioByJSONString(`{"test-qwen38-omni-realtime":4}`)
	ratio_setting.UpdateAudioCompletionRatioByJSONString(`{"test-qwen38-omni-realtime":2}`)
	t.Cleanup(func() {
		ratio_setting.UpdateCompletionRatioByJSONString(`{}`)
		ratio_setting.UpdateAudioRatioByJSONString(`{}`)
		ratio_setting.UpdateAudioCompletionRatioByJSONString(`{}`)
	})

	tests := []struct {
		name              string
		billingPref       string
		trusted           bool
		modelName         string
		modelRatio        float64
		tieredExpr        string
		preTurns          []dto.RealtimeUsage
		finalUsage        dto.RealtimeUsage
		wantQuota         int
		wantSubAmountUsed int64
	}{
		{
			name:        "wallet model ratio multi-turn charges once",
			billingPref: "wallet_only",
			modelName:   omniModel,
			modelRatio:  0.10274,
			preTurns: []dto.RealtimeUsage{
				{
					TotalTokens:        27,
					InputTokens:        25,
					OutputTokens:       2,
					InputTokenDetails:  dto.InputTokenDetails{TextTokens: 25},
					OutputTokenDetails: dto.OutputTokenDetails{TextTokens: 2},
				},
				{
					TotalTokens:        227,
					InputTokens:        125,
					OutputTokens:       102,
					InputTokenDetails:  dto.InputTokenDetails{TextTokens: 25, AudioTokens: 100},
					OutputTokenDetails: dto.OutputTokenDetails{TextTokens: 2, AudioTokens: 100},
				},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:        227,
				InputTokens:        125,
				OutputTokens:       102,
				InputTokenDetails:  dto.InputTokenDetails{TextTokens: 25, AudioTokens: 100},
				OutputTokenDetails: dto.OutputTokenDetails{TextTokens: 2, AudioTokens: 100},
			},
			// (25 + 2*3 + 100*4 + 100*4*2) * 0.10274 = 1231 * 0.10274 = 126.47294 -> 126
			wantQuota: 126,
		},
		{
			name:        "trusted high-balance wallet charges once",
			billingPref: "wallet_only",
			trusted:     true,
			modelName:   "qwen-audio-4-asr-streaming",
			tieredExpr:  `tier("原价", p * 2.054795)`,
			preTurns: []dto.RealtimeUsage{
				{TotalTokens: 500, InputTokens: 500, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 500}},
				{TotalTokens: 1000, InputTokens: 1000, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 1000}},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:       1000,
				InputTokens:       1000,
				InputTokenDetails: dto.InputTokenDetails{AudioTokens: 1000},
			},
			// 1000 * 2.054795 / 1e6 * 500000 = 1027.3975 -> 1027
			wantQuota: 1027,
		},
		{
			name:        "tiered expr pure ai variable bills audio tokens",
			billingPref: "wallet_only",
			modelName:   "qwen-audio-4-asr-streaming",
			tieredExpr:  `tier("原价", ai * 2.054795)`,
			preTurns: []dto.RealtimeUsage{
				{TotalTokens: 1000, InputTokens: 1000, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 1000}},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:       1000,
				InputTokens:       1000,
				InputTokenDetails: dto.InputTokenDetails{AudioTokens: 1000},
			},
			wantQuota: 1027,
		},
		{
			name:        "tiered expr mixed text and audio ai/ao variables",
			billingPref: "wallet_only",
			modelName:   omniModel,
			tieredExpr:  `tier("原价", p * 1.5 + c * 4.5 + ai * 6 + ao * 12)`,
			preTurns: []dto.RealtimeUsage{
				{
					TotalTokens:        250,
					InputTokens:        150,
					OutputTokens:       100,
					InputTokenDetails:  dto.InputTokenDetails{TextTokens: 50, AudioTokens: 100},
					OutputTokenDetails: dto.OutputTokenDetails{TextTokens: 40, AudioTokens: 60},
				},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:        250,
				InputTokens:        150,
				OutputTokens:       100,
				InputTokenDetails:  dto.InputTokenDetails{TextTokens: 50, AudioTokens: 100},
				OutputTokenDetails: dto.OutputTokenDetails{TextTokens: 40, AudioTokens: 60},
			},
			// (50*1.5 + 40*4.5 + 100*6 + 60*12) / 1e6 * 500000 = (75 + 180 + 600 + 720) * 0.5 = 787.5 -> 788
			wantQuota: 788,
		},
		{
			name:        "over-reserved mid-stream refunds excess on final settle",
			billingPref: "wallet_only",
			modelName:   "qwen-audio-4-asr-streaming",
			tieredExpr:  `tier("原价", p * 2.054795)`,
			preTurns: []dto.RealtimeUsage{
				// 流式字节估算 10 秒（167 tokens）预扣 172 quota，最终百炼实报 8 秒（133 tokens = 137 quota）
				{TotalTokens: 167, InputTokens: 167, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 167}},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:       133,
				InputTokens:       133,
				InputTokenDetails: dto.InputTokenDetails{AudioTokens: 133},
			},
			// 133 * 2.054795 * 0.5 = 136.6438675 -> 137
			wantQuota: 137,
		},
		{
			name:        "subscription multi-turn charges once",
			billingPref: "subscription_only",
			modelName:   "qwen-audio-4-asr-streaming",
			tieredExpr:  `tier("原价", p * 2.054795)`,
			preTurns: []dto.RealtimeUsage{
				{TotalTokens: 67, InputTokens: 67, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 67}},
				{TotalTokens: 167, InputTokens: 167, InputTokenDetails: dto.InputTokenDetails{AudioTokens: 167}},
			},
			finalUsage: dto.RealtimeUsage{
				TotalTokens:       167,
				InputTokens:       167,
				InputTokenDetails: dto.InputTokenDetails{AudioTokens: 167},
			},
			// 167 * 2.054795 * 0.5 = 171.5753825 -> 172
			wantQuota:         172,
			wantSubAmountUsed: 172,
		},
		{
			name:              "subscription zero usage refunds initial pre-consume",
			billingPref:       "subscription_only",
			modelName:         "qwen-audio-4-asr-streaming",
			tieredExpr:        `tier("原价", p * 2.054795)`,
			finalUsage:        dto.RealtimeUsage{},
			wantQuota:         0,
			wantSubAmountUsed: 0,
		},
	}

	for idx, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const startQuota = 500_000
			if tc.trusted {
				operation_setting.GetQuotaSetting().TrustQuotaUSD = 0.1
			} else {
				operation_setting.GetQuotaSetting().TrustQuotaUSD = 0
			}

			user := model.User{
				Username: "wss_user_" + tc.name,
				AffCode:  "aff-wss-" + tc.name,
				Quota:    startQuota,
				Status:   common.UserStatusEnabled,
			}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{
				UserId:      user.Id,
				Key:         "wss-token-" + tc.name,
				Name:        "wss-tok",
				RemainQuota: startQuota,
				Status:      common.TokenStatusEnabled,
			}
			require.NoError(t, db.Create(&token).Error)
			ch := model.Channel{
				Name:   "wss-ch",
				Key:    "unused",
				Status: common.ChannelStatusEnabled,
			}
			require.NoError(t, db.Create(&ch).Error)

			var subID int
			if tc.billingPref == "subscription_only" {
				plan := model.SubscriptionPlan{Title: "wss-sub-plan"}
				require.NoError(t, db.Create(&plan).Error)
				sub := model.UserSubscription{
					UserId:      user.Id,
					PlanId:      plan.Id,
					Status:      "active",
					AmountTotal: startQuota,
					AmountUsed:  0,
					StartTime:   time.Now().Add(-time.Hour).Unix(),
					EndTime:     time.Now().Add(time.Hour).Unix(),
				}
				require.NoError(t, db.Create(&sub).Error)
				subID = sub.Id
			}

			reqID := "wss-req-" + tc.name
			ctx := newWssQuotaTestContext(reqID, token.Name)
			ctx.Set("token_quota", startQuota)

			info := &relaycommon.RelayInfo{
				RequestId:       reqID,
				UserId:          user.Id,
				TokenId:         token.Id,
				TokenKey:        token.Key,
				ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: tc.modelName},
				OriginModelName: tc.modelName,
				UsingGroup:      "default",
				UserGroup:       "default",
				UserSetting:     dto.UserSetting{BillingPreference: tc.billingPref},
				StartTime:       time.Now(),
				IsStream:        true,
				RelayMode:       relayconstant.RelayModeRealtime,
				RelayFormat:     relaytypes.RelayFormatOpenAIRealtime,
				PriceData: hosttypes.PriceData{
					ModelRatio:     tc.modelRatio,
					GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
				},
			}
			if tc.tieredExpr != "" {
				info.TieredBillingSnapshot = makeWssTieredSnapshot(tc.tieredExpr, 1)
			}

			apiErr := PreConsumeBilling(ctx, 0, info)
			require.Nil(t, apiErr, "case %d PreConsumeBilling failed", idx)

			for _, turn := range tc.preTurns {
				_, err := PreWssConsumeQuota(ctx, info, &turn)
				require.NoError(t, err)
			}

			PostWssConsumeQuota(ctx, info, tc.modelName, &tc.finalUsage, nil)

			var gotUser model.User
			require.NoError(t, db.First(&gotUser, user.Id).Error)
			var gotToken model.Token
			require.NoError(t, db.First(&gotToken, token.Id).Error)
			var gotChannel model.Channel
			require.NoError(t, db.First(&gotChannel, ch.Id).Error)
			var gotLog model.Log
			require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&gotLog).Error)

			assert.Equal(t, tc.wantQuota, gotLog.Quota, "consume log quota mismatch")
			assert.Equal(t, tc.wantQuota, gotUser.UsedQuota, "user used_quota mismatch")
			assert.EqualValues(t, tc.wantQuota, gotChannel.UsedQuota, "channel used_quota mismatch")
			assert.Equal(t, startQuota-tc.wantQuota, gotToken.RemainQuota, "token remain_quota mismatch")
			assert.Equal(t, tc.wantQuota, gotToken.UsedQuota, "token used_quota mismatch")

			if tc.billingPref == "subscription_only" {
				var gotSub model.UserSubscription
				require.NoError(t, db.First(&gotSub, subID).Error)
				assert.Equal(t, tc.wantSubAmountUsed, gotSub.AmountUsed, "subscription amount_used mismatch")
				assert.Equal(t, startQuota, gotUser.Quota, "subscription billing should not deduct wallet")
			} else {
				assert.Equal(t, startQuota-tc.wantQuota, gotUser.Quota, "wallet quota must be deducted exactly once")
			}
		})
	}
}

func TestWssBillingInsufficientQuotaAndSettlementConsistency(t *testing.T) {
	db, logDB := setupWssQuotaTestDB(t)
	operation_setting.GetQuotaSetting().TrustQuotaUSD = 0

	t.Run("limited token insufficient rolls back wallet reserve", func(t *testing.T) {
		user := model.User{Username: "tok_low_user", AffCode: "aff-tok-low", Quota: 1000, Status: common.UserStatusEnabled}
		require.NoError(t, db.Create(&user).Error)
		token := model.Token{UserId: user.Id, Key: "tok-low-key", Name: "low", RemainQuota: 20, Status: common.TokenStatusEnabled}
		require.NoError(t, db.Create(&token).Error)
		ch := model.Channel{Name: "ch1", Key: "k", Status: common.ChannelStatusEnabled}
		require.NoError(t, db.Create(&ch).Error)

		ctx := newWssQuotaTestContext("req-tok-low", token.Name)
		info := &relaycommon.RelayInfo{
			RequestId:             "req-tok-low",
			UserId:                user.Id,
			TokenId:               token.Id,
			TokenKey:              token.Key,
			ChannelMeta:           &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: "qwen-audio-4-asr-streaming"},
			OriginModelName:       "qwen-audio-4-asr-streaming",
			UsingGroup:            "default",
			UserGroup:             "default",
			UserSetting:           dto.UserSetting{BillingPreference: "wallet_only"},
			StartTime:             time.Now(),
			IsStream:              true,
			RelayFormat:           relaytypes.RelayFormatOpenAIRealtime,
			PriceData:             hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			TieredBillingSnapshot: makeWssTieredSnapshot(`tier("原价", p * 2.054795)`, 1),
		}
		require.Nil(t, PreConsumeBilling(ctx, 0, info))

		// 需要 69 quota，用户钱包足够但令牌仅剩 20 quota -> 失败且钱包必须回滚回 1000。
		_, err := PreWssConsumeQuota(ctx, info, &dto.RealtimeUsage{
			TotalTokens:       67,
			InputTokens:       67,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 67},
		})
		require.Error(t, err)
		var apiErr *relaytypes.NewAPIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, relaytypes.ErrorCodePreConsumeTokenQuotaFailed, apiErr.GetErrorCode())
		assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)

		var gotUser model.User
		require.NoError(t, db.First(&gotUser, user.Id).Error)
		var gotToken model.Token
		require.NoError(t, db.First(&gotToken, token.Id).Error)
		assert.Equal(t, 1000, gotUser.Quota, "wallet must be rolled back when token reserve fails")
		assert.Equal(t, 20, gotToken.RemainQuota, "token quota must stay untouched")
	})

	t.Run("subscription cap exceeded keeps log aligned with actual deducted quota", func(t *testing.T) {
		user := model.User{Username: "sub_cap_user", AffCode: "aff-sub-cap", Quota: 1000, Status: common.UserStatusEnabled}
		require.NoError(t, db.Create(&user).Error)
		token := model.Token{UserId: user.Id, Key: "sub-cap-key", Name: "sub", RemainQuota: 1000, Status: common.TokenStatusEnabled}
		require.NoError(t, db.Create(&token).Error)
		ch := model.Channel{Name: "ch2", Key: "k", Status: common.ChannelStatusEnabled}
		require.NoError(t, db.Create(&ch).Error)
		plan := model.SubscriptionPlan{Title: "small-sub"}
		require.NoError(t, db.Create(&plan).Error)
		sub := model.UserSubscription{
			UserId:      user.Id,
			PlanId:      plan.Id,
			Status:      "active",
			AmountTotal: 100, // 订阅总额仅 100 quota
			AmountUsed:  0,
			StartTime:   time.Now().Add(-time.Hour).Unix(),
			EndTime:     time.Now().Add(time.Hour).Unix(),
		}
		require.NoError(t, db.Create(&sub).Error)

		ctx := newWssQuotaTestContext("req-sub-cap", token.Name)
		info := &relaycommon.RelayInfo{
			RequestId:             "req-sub-cap",
			UserId:                user.Id,
			TokenId:               token.Id,
			TokenKey:              token.Key,
			ChannelMeta:           &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: "qwen-audio-4-asr-streaming"},
			OriginModelName:       "qwen-audio-4-asr-streaming",
			UsingGroup:            "default",
			UserGroup:             "default",
			UserSetting:           dto.UserSetting{BillingPreference: "subscription_only"},
			StartTime:             time.Now(),
			IsStream:              true,
			RelayFormat:           relaytypes.RelayFormatOpenAIRealtime,
			PriceData:             hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			TieredBillingSnapshot: makeWssTieredSnapshot(`tier("原价", p * 2.054795)`, 1),
		}
		require.Nil(t, PreConsumeBilling(ctx, 0, info))

		// 第 1 轮 4s（67 tokens -> 69 quota <= 100）预扣成功。
		_, err := PreWssConsumeQuota(ctx, info, &dto.RealtimeUsage{
			TotalTokens:       67,
			InputTokens:       67,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 67},
		})
		require.NoError(t, err)

		// 第 2 轮累计 10s（167 tokens -> 172 quota > 100）预扣被订阅上限拒绝。
		_, err = PreWssConsumeQuota(ctx, info, &dto.RealtimeUsage{
			TotalTokens:       167,
			InputTokens:       167,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 167},
		})
		require.Error(t, err)

		// 即使终态带着累计 167 tokens（应收 172 quota）进入 PostWssConsumeQuota，
		// 订阅结算失败后统计与消费日志必须按实际已扣的 69 quota 落账，并在 admin_info 记下缺口。
		PostWssConsumeQuota(ctx, info, "qwen-audio-4-asr-streaming", &dto.RealtimeUsage{
			TotalTokens:       167,
			InputTokens:       167,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 167},
		}, nil)

		var gotSub model.UserSubscription
		require.NoError(t, db.First(&gotSub, sub.Id).Error)
		var gotUser model.User
		require.NoError(t, db.First(&gotUser, user.Id).Error)
		var gotToken model.Token
		require.NoError(t, db.First(&gotToken, token.Id).Error)
		var gotLog model.Log
		require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&gotLog).Error)

		assert.EqualValues(t, 69, gotSub.AmountUsed)
		assert.Equal(t, 69, gotUser.UsedQuota)
		assert.Equal(t, 1000-69, gotToken.RemainQuota)
		assert.Equal(t, 69, gotLog.Quota)

		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(gotLog.Other, &other))
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, float64(172), adminInfo["expected_quota"])
		assert.NotEmpty(t, adminInfo["settlement_error"])
	})

	t.Run("per-call UsePrice charges exact ModelPrice once", func(t *testing.T) {
		user := model.User{Username: "per_call_user", AffCode: "aff-per-call", Quota: 100_000, Status: common.UserStatusEnabled}
		require.NoError(t, db.Create(&user).Error)
		token := model.Token{UserId: user.Id, Key: "per-call-key", Name: "per-call", RemainQuota: 100_000, Status: common.TokenStatusEnabled}
		require.NoError(t, db.Create(&token).Error)
		ch := model.Channel{Name: "ch-per-call", Key: "k", Status: common.ChannelStatusEnabled}
		require.NoError(t, db.Create(&ch).Error)

		ctx := newWssQuotaTestContext("req-per-call", token.Name)
		// ModelPrice = $0.02 -> 0.02 * 500000 = 10000 quota
		info := &relaycommon.RelayInfo{
			RequestId:       "req-per-call",
			UserId:          user.Id,
			TokenId:         token.Id,
			TokenKey:        token.Key,
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: "per-call-realtime"},
			OriginModelName: "per-call-realtime",
			UsingGroup:      "default",
			UserGroup:       "default",
			UserSetting:     dto.UserSetting{BillingPreference: "wallet_only"},
			ForcePreConsume: true,
			StartTime:       time.Now(),
			IsStream:        true,
			RelayFormat:     relaytypes.RelayFormatOpenAIRealtime,
			PriceData: hosttypes.PriceData{
				UsePrice:       true,
				ModelPrice:     0.02,
				GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
			},
		}
		require.Nil(t, PreConsumeBilling(ctx, 10000, info))

		target, err := PreWssConsumeQuota(ctx, info, &dto.RealtimeUsage{
			TotalTokens:       100,
			InputTokens:       60,
			OutputTokens:      40,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 60},
		})
		require.NoError(t, err)
		assert.Equal(t, 10000, target)

		PostWssConsumeQuota(ctx, info, "per-call-realtime", &dto.RealtimeUsage{
			TotalTokens:       100,
			InputTokens:       60,
			OutputTokens:      40,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: 60},
		}, nil)

		var gotUser model.User
		require.NoError(t, db.First(&gotUser, user.Id).Error)
		var gotToken model.Token
		require.NoError(t, db.First(&gotToken, token.Id).Error)
		var gotLog model.Log
		require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&gotLog).Error)

		assert.Equal(t, 10000, gotLog.Quota)
		assert.Equal(t, 100_000-10000, gotUser.Quota)
		assert.Equal(t, 10000, gotUser.UsedQuota)
		assert.Equal(t, 100_000-10000, gotToken.RemainQuota)
		assert.Equal(t, 10000, gotToken.UsedQuota)
	})

	t.Run("saturation clamp recorded to consume log admin_info", func(t *testing.T) {
		user := model.User{Username: "clamp_user", AffCode: "aff-clamp", Quota: common.MaxQuota, Status: common.UserStatusEnabled}
		require.NoError(t, db.Create(&user).Error)
		token := model.Token{UserId: user.Id, Key: "clamp-key", Name: "clamp", RemainQuota: common.MaxQuota, UnlimitedQuota: true, Status: common.TokenStatusEnabled}
		require.NoError(t, db.Create(&token).Error)
		ch := model.Channel{Name: "ch3", Key: "k", Status: common.ChannelStatusEnabled}
		require.NoError(t, db.Create(&ch).Error)

		ctx := newWssQuotaTestContext("req-clamp", token.Name)
		info := &relaycommon.RelayInfo{
			RequestId:       "req-clamp",
			UserId:          user.Id,
			TokenId:         token.Id,
			TokenKey:        token.Key,
			TokenUnlimited:  true,
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: ch.Id, UpstreamModelName: "qwen-audio-4-asr-streaming"},
			OriginModelName: "qwen-audio-4-asr-streaming",
			UsingGroup:      "default",
			UserGroup:       "default",
			UserSetting:     dto.UserSetting{BillingPreference: "wallet_only"},
			StartTime:       time.Now(),
			IsStream:        true,
			RelayFormat:     relaytypes.RelayFormatOpenAIRealtime,
			PriceData:       hosttypes.PriceData{ModelRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
		}
		require.Nil(t, PreConsumeBilling(ctx, 0, info))

		tokens := ConvertAudioDurationToTokens(info, 1e12)
		PostWssConsumeQuota(ctx, info, "qwen-audio-4-asr-streaming", &dto.RealtimeUsage{
			TotalTokens:       tokens,
			InputTokens:       tokens,
			InputTokenDetails: dto.InputTokenDetails{AudioTokens: tokens},
		}, nil)

		var gotLog model.Log
		require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&gotLog).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(gotLog.Other, &other))
		adminInfo, ok := other["admin_info"].(map[string]any)
		require.True(t, ok)
		assert.NotNil(t, adminInfo["quota_saturation"])
	})
}
