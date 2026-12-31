package dto

import (
	"testing"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRealtimeUsageUnmarshalJSON(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		want     RealtimeUsage
		wantFail bool
	}{
		{
			name: "openai singular details",
			raw: `{
				"total_tokens": 120,
				"input_tokens": 80,
				"output_tokens": 40,
				"input_token_details": {"text_tokens": 30, "audio_tokens": 50, "cached_tokens": 10},
				"output_token_details": {"text_tokens": 15, "audio_tokens": 25}
			}`,
			want: RealtimeUsage{
				TotalTokens:  120,
				InputTokens:  80,
				OutputTokens: 40,
				InputTokenDetails: InputTokenDetails{
					TextTokens:   30,
					AudioTokens:  50,
					CachedTokens: 10,
				},
				OutputTokenDetails: OutputTokenDetails{
					TextTokens:  15,
					AudioTokens: 25,
				},
			},
		},
		{
			name: "bailian plural details",
			raw: `{
				"total_tokens": 27,
				"input_tokens": 25,
				"output_tokens": 2,
				"input_tokens_details": {"text_tokens": 20, "audio_tokens": 5},
				"output_tokens_details": {"text_tokens": 2, "audio_tokens": 0}
			}`,
			want: RealtimeUsage{
				TotalTokens:  27,
				InputTokens:  25,
				OutputTokens: 2,
				InputTokenDetails: InputTokenDetails{
					TextTokens:  20,
					AudioTokens: 5,
				},
				OutputTokenDetails: OutputTokenDetails{
					TextTokens: 2,
				},
			},
		},
		{
			name: "singular takes precedence when both exist",
			raw: `{
				"total_tokens": 50,
				"input_tokens": 30,
				"output_tokens": 20,
				"input_token_details": {"text_tokens": 10, "audio_tokens": 20},
				"input_tokens_details": {"text_tokens": 99, "audio_tokens": 99},
				"output_token_details": {"text_tokens": 5, "audio_tokens": 15},
				"output_tokens_details": {"text_tokens": 88, "audio_tokens": 88}
			}`,
			want: RealtimeUsage{
				TotalTokens:  50,
				InputTokens:  30,
				OutputTokens: 20,
				InputTokenDetails: InputTokenDetails{
					TextTokens:  10,
					AudioTokens: 20,
				},
				OutputTokenDetails: OutputTokenDetails{
					TextTokens:  5,
					AudioTokens: 15,
				},
			},
		},
		{
			name: "null and empty details stay zero",
			raw: `{
				"total_tokens": 10,
				"input_tokens": 6,
				"output_tokens": 4,
				"input_token_details": null,
				"input_tokens_details": null,
				"output_tokens_details": {}
			}`,
			want: RealtimeUsage{
				TotalTokens:  10,
				InputTokens:  6,
				OutputTokens: 4,
			},
		},
		{
			name:     "invalid json returns error",
			raw:      `{"total_tokens": "bad"}`,
			wantFail: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got RealtimeUsage
			err := kitutil.Unmarshal([]byte(tc.raw), &got)
			if tc.wantFail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRealtimeEventResponseDoneWithBailianUsage(t *testing.T) {
	raw := `{
		"type": "response.done",
		"response": {
			"usage": {
				"total_tokens": 27,
				"input_tokens": 25,
				"output_tokens": 2,
				"input_tokens_details": {"text_tokens": 25},
				"output_tokens_details": {"text_tokens": 2}
			}
		}
	}`
	var evt RealtimeEvent
	require.NoError(t, kitutil.Unmarshal([]byte(raw), &evt))
	require.NotNil(t, evt.Response)
	require.NotNil(t, evt.Response.Usage)
	assert.Equal(t, 27, evt.Response.Usage.TotalTokens)
	assert.Equal(t, 25, evt.Response.Usage.InputTokenDetails.TextTokens)
	assert.Equal(t, 2, evt.Response.Usage.OutputTokenDetails.TextTokens)
}
