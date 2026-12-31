package dto

import (
	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"github.com/QuantumNous/new-api/relaykit/types"
)

const (
	RealtimeEventTypeError              = "error"
	RealtimeEventTypeSessionUpdate      = "session.update"
	RealtimeEventTypeConversationCreate = "conversation.item.create"
	RealtimeEventTypeResponseCreate     = "response.create"
	RealtimeEventInputAudioBufferAppend = "input_audio_buffer.append"
)

const (
	RealtimeEventTypeResponseDone                   = "response.done"
	RealtimeEventTypeSessionUpdated                 = "session.updated"
	RealtimeEventTypeSessionCreated                 = "session.created"
	RealtimeEventResponseAudioDelta                 = "response.audio.delta"
	RealtimeEventResponseAudioTranscriptionDelta    = "response.audio_transcript.delta"
	RealtimeEventResponseFunctionCallArgumentsDelta = "response.function_call_arguments.delta"
	RealtimeEventResponseFunctionCallArgumentsDone  = "response.function_call_arguments.done"
	RealtimeEventConversationItemCreated            = "conversation.item.created"
)

type RealtimeEvent struct {
	EventId string `json:"event_id"`
	Type    string `json:"type"`
	//PreviousItemId string `json:"previous_item_id"`
	Session  *RealtimeSession   `json:"session,omitempty"`
	Item     *RealtimeItem      `json:"item,omitempty"`
	Error    *types.OpenAIError `json:"error,omitempty"`
	Response *RealtimeResponse  `json:"response,omitempty"`
	Delta    string             `json:"delta,omitempty"`
	Audio    string             `json:"audio,omitempty"`
}

type RealtimeResponse struct {
	Usage *RealtimeUsage `json:"usage"`
}

type RealtimeUsage struct {
	TotalTokens        int                `json:"total_tokens"`
	InputTokens        int                `json:"input_tokens"`
	OutputTokens       int                `json:"output_tokens"`
	InputTokenDetails  InputTokenDetails  `json:"input_token_details"`
	OutputTokenDetails OutputTokenDetails `json:"output_token_details"`
}

// UnmarshalJSON 解析实时接口用量，同时兼容 OpenAI 单数键名
// （input_token_details / output_token_details）与阿里云百炼复数键名
// （input_tokens_details / output_tokens_details）。
// @param data 原始 JSON 字节流。
// @return JSON 反序列化失败时返回错误。
func (u *RealtimeUsage) UnmarshalJSON(data []byte) error {
	var raw struct {
		TotalTokens         int                 `json:"total_tokens"`
		InputTokens         int                 `json:"input_tokens"`
		OutputTokens        int                 `json:"output_tokens"`
		InputTokenDetails   *InputTokenDetails  `json:"input_token_details"`
		OutputTokenDetails  *OutputTokenDetails `json:"output_token_details"`
		InputTokensDetails  *InputTokenDetails  `json:"input_tokens_details"`
		OutputTokensDetails *OutputTokenDetails `json:"output_tokens_details"`
	}
	if err := kitutil.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = RealtimeUsage{
		TotalTokens:  raw.TotalTokens,
		InputTokens:  raw.InputTokens,
		OutputTokens: raw.OutputTokens,
	}
	// 优先保留 OpenAI 原生单数键名，缺失时回退百炼复数键名，避免明细静默归零。
	if raw.InputTokenDetails != nil {
		u.InputTokenDetails = *raw.InputTokenDetails
	} else if raw.InputTokensDetails != nil {
		u.InputTokenDetails = *raw.InputTokensDetails
	}
	if raw.OutputTokenDetails != nil {
		u.OutputTokenDetails = *raw.OutputTokenDetails
	} else if raw.OutputTokensDetails != nil {
		u.OutputTokenDetails = *raw.OutputTokensDetails
	}
	return nil
}

type RealtimeSession struct {
	Modalities              []string                `json:"modalities"`
	Instructions            string                  `json:"instructions"`
	Voice                   string                  `json:"voice"`
	InputAudioFormat        string                  `json:"input_audio_format"`
	OutputAudioFormat       string                  `json:"output_audio_format"`
	InputAudioTranscription InputAudioTranscription `json:"input_audio_transcription"`
	TurnDetection           any                     `json:"turn_detection"`
	Tools                   []RealTimeTool          `json:"tools"`
	ToolChoice              string                  `json:"tool_choice"`
	Temperature             float64                 `json:"temperature"`
	//MaxResponseOutputTokens int                     `json:"max_response_output_tokens"`
}

type InputAudioTranscription struct {
	Model string `json:"model"`
}

type RealTimeTool struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

type RealtimeItem struct {
	Id        string            `json:"id"`
	Type      string            `json:"type"`
	Status    string            `json:"status"`
	Role      string            `json:"role"`
	Content   []RealtimeContent `json:"content"`
	Name      *string           `json:"name,omitempty"`
	ToolCalls any               `json:"tool_calls,omitempty"`
	CallId    string            `json:"call_id,omitempty"`
}
type RealtimeContent struct {
	Type       string `json:"type"`
	Text       string `json:"text,omitempty"`
	Audio      string `json:"audio,omitempty"` // Base64-encoded audio bytes.
	Transcript string `json:"transcript,omitempty"`
}
