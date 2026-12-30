package rpc

import (
	"encoding/json"
	"fmt"
	"strconv"
)

const Version = "2.0"

// Request is a JSON-RPC request or notification. An omitted or null ID
// identifies a notification.
type Request struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Method  string           `json:"method"`
	Params  *json.RawMessage `json:"params,omitempty"`
}

func (r *Request) IsNotification() bool {
	return len(r.ID) == 0 || string(r.ID) == "null"
}

func NewRequest(id int, method string, params any) (*Request, error) {
	paramsBytes, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal request params: %w", err)
	}
	idBytes, err := json.Marshal(id)
	if err != nil {
		return nil, fmt.Errorf("marshal request id: %w", err)
	}
	return &Request{
		JSONRPC: Version,
		ID:      json.RawMessage(idBytes),
		Method:  method,
		Params:  new(json.RawMessage(paramsBytes)),
	}, nil
}

// Notification is a JSON-RPC notification sent from the server to the client.
type Notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

func SuccessResponse(id json.RawMessage, v any) Response {
	return Response{
		JSONRPC: Version,
		ID:      id,
		Result:  v,
	}
}

func ErrorResponse(id json.RawMessage, code int, err error) Response {
	return Response{
		JSONRPC: Version,
		ID:      id,
		Error: &Error{
			Code:    code,
			Message: err.Error(),
		},
	}
}

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", strconv.Itoa(e.Code), e.Message)
}

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)
