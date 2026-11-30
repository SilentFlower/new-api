package relay

import (
	"errors"
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/gorilla/websocket"
)

const responsesWSEventTypeResponseInterrupt = "response.interrupt"

// handleResponsesWSControl 将控制事件交给当前轮，或交给仍连接着的上游。
func (s *responsesWSSession) handleResponsesWSControl(event responsesWSCreateEvent, streamID string, message []byte) {
	control := responsesWSControl{body: message, eventID: event.EventID, streamID: streamID}
	switch event.Type {
	case "response.cancel":
	case responsesWSEventTypeResponseInterrupt:
		var target struct {
			ResponseID string `json:"response_id"`
		}
		if err := common.Unmarshal(message, &target); err != nil || strings.TrimSpace(target.ResponseID) == "" {
			s.sendError(event.EventID, streamID, newResponsesWSInvalidRequestError(errors.New("response.interrupt requires a response_id")))
			return
		}
		control.interruptResponseID = target.ResponseID
	default:
		s.sendError(event.EventID, streamID, newResponsesWSInvalidRequestError(fmt.Errorf("unsupported websocket event %q", event.Type)))
		return
	}

	if state := s.getCurrent(); state != nil {
		upstreamDone := state.upstreamDone.Load()
		if upstreamDone != nil {
			control.received = make(chan struct{})
		}
		select {
		case state.controls <- control:
			// 准备上游请求时继续读客户端连接，才能及时传播断开信号。
			if upstreamDone == nil {
				return
			}
			select {
			case <-control.received:
				return
			case <-*upstreamDone:
				return
			case <-state.done:
				// 入队时轮次可能已在收尾。只把尚未取走的控制帧交给空闲连接。
				select {
				case <-control.received:
					return
				default:
				}
			case <-s.ctx.Done():
				return
			}
		case <-state.done:
		case <-s.ctx.Done():
			return
		default:
			s.sendError(event.EventID, streamID, newResponsesWSInvalidRequestError(errors.New("a response control event is already pending")))
			return
		}
	}

	if s.ctx.Err() != nil {
		return
	}
	if s.getTarget() == nil {
		s.sendError(event.EventID, streamID, newResponsesWSInvalidRequestError(errors.New("no upstream connection for a response control event")))
		return
	}
	// 客户端读循环负责开启新轮。当前控制帧转发完之前，上一轮的目标连接不会被下一轮替换。
	if err := control.validateInterruptTarget(s.lastResponseID, s.lastResponseStreamID); err != nil {
		s.sendError(event.EventID, streamID, newResponsesWSInvalidRequestError(err))
		return
	}
	if err := s.writeTarget(websocket.TextMessage, message); err != nil {
		s.shutdown(websocket.CloseInternalServerErr, "")
	}
}

func (c responsesWSControl) validateInterruptTarget(responseID, streamID string) error {
	if c.interruptResponseID != "" && (c.interruptResponseID != responseID || c.streamID != "" && c.streamID != streamID) {
		return errors.New("response.interrupt does not match a response on this stream")
	}
	return nil
}

func responsesWSInterruptAcknowledges(control []byte, responseID string) bool {
	return responseID != "" && len(control) != 0 &&
		ojson.GetBytesNoCopy(control, "type").String() == responsesWSEventTypeResponseInterrupt &&
		ojson.GetBytesNoCopy(control, "response_id").String() == responseID
}
