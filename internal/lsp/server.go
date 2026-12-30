package lsp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"

	"github.com/nefelibetas/GoImplens/internal/rpc"
)

// Version is set via ldflags at build time.
var Version = "1.0.0"

type Server struct {
	handlers HandlerRegistry
	ml       *ModuleLoader
	nextID   atomic.Int64

	writeMu sync.Mutex
	out     io.Writer

	// clientSupportsRefresh records workspace.codeLens.refreshSupport from
	// the initialize request.
	clientSupportsRefresh atomic.Bool

	docsMu sync.Mutex
	docs   map[string]*documentState
}

type documentState struct {
	path     string
	current  string
	saved    string
	baseline string
	module   *Module
}

func NewServer() *Server {
	srv := &Server{
		handlers: make(HandlerRegistry),
		ml:       NewModuleLoader(),
		docs:     make(map[string]*documentState),
	}
	srv.ml.SetOnReloaded(srv.refreshCodeLenses)

	RegisterHandler(srv, "initialize", srv.Initialize)
	RegisterHandler(srv, "initialized", srv.Initialized)
	RegisterHandler(srv, "textDocument/didOpen", srv.TextDocumentDidOpen)
	RegisterHandler(srv, "textDocument/didChange", srv.TextDocumentDidChange)
	RegisterHandler(srv, "textDocument/didClose", srv.TextDocumentDidClose)
	RegisterHandler(srv, "textDocument/codeLens", srv.TextDocumentCodeLens)
	RegisterHandler(srv, "codeLens/resolve", srv.CodeLensResolve)
	RegisterHandler(srv, "textDocument/didSave", srv.TextDocumentDidSave)
	RegisterHandler(srv, "workspace/didChangeWatchedFiles", srv.WorkspaceDidChangeWatchedFiles)
	RegisterHandler(srv, "workspace/didChangeConfiguration", srv.WorkspaceDidChangeConfiguration)
	RegisterHandler(srv, "shutdown", srv.Shutdown)
	RegisterHandler(srv, "exit", srv.Exit)
	return srv
}

// Handle reads JSON-RPC messages from r and writes responses to w until EOF.
func (srv *Server) Handle(r *bufio.Reader, w io.Writer) {
	srv.writeMu.Lock()
	srv.out = w
	srv.writeMu.Unlock()

	for {
		body, err := Parse(r)
		if err != nil {
			if errors.Is(err, os.ErrClosed) || errors.Is(err, io.EOF) {
				return
			}
			log.Printf("failed to read message: %v\n", err)
			return
		}

		var req rpc.Request
		if err := json.Unmarshal(body, &req); err != nil {
			log.Printf("failed to unmarshal request: %v\n", err)
			continue
		}
		// A message without a method is a response to a server-initiated
		// request (e.g. workspace/codeLens/refresh); nothing to do.
		if req.Method == "" {
			continue
		}
		s := &Session{srv: srv, Request: req}
		if err := srv.Dispatch(s); err != nil {
			log.Printf("failed to process request %s: %v\n", req.Method, err)
		}
		if req.Method == "exit" {
			return
		}
	}
}

func (srv *Server) send(v any) error {
	srv.writeMu.Lock()
	defer srv.writeMu.Unlock()
	if srv.out == nil {
		return fmt.Errorf("output not initialized")
	}
	return Respond(srv.out, v)
}

func (srv *Server) refreshCodeLenses() {
	if !srv.clientSupportsRefresh.Load() {
		return
	}
	id := int(srv.nextID.Add(1))
	req, err := rpc.NewRequest(id, "workspace/codeLens/refresh", map[string]any{})
	if err != nil {
		return
	}
	if err := srv.send(req); err != nil {
		log.Printf("failed to send codeLens refresh: %v\n", err)
	}
}

func (srv *Server) Dispatch(s *Session) error {
	handler, ok := srv.handlers[s.Method]
	if !ok {
		if s.IsNotification() {
			return nil
		}
		return s.Respond(rpc.ErrorResponse(s.ID, rpc.CodeMethodNotFound, fmt.Errorf("unknown method: %s", s.Method)))
	}
	return handler(s)
}

type Handler[T any, R any] func(*Session, T) (R, error)
type HandlerRegistry map[string]func(*Session) error

func RegisterHandler[T any, R any](srv *Server, method string, fn Handler[T, R]) {
	srv.handlers[method] = func(s *Session) error {
		var param T
		if s.Params != nil && len(*s.Params) > 0 {
			if err := json.Unmarshal(*s.Params, &param); err != nil {
				if s.IsNotification() {
					return nil
				}
				return s.Respond(rpc.ErrorResponse(s.ID, rpc.CodeParseError, err))
			}
		}
		v, err := fn(s, param)
		if s.IsNotification() {
			// Notifications (didSave, didChangeWatchedFiles, initialized,
			// exit) must never receive a response.
			return nil
		}
		if err != nil {
			return s.Respond(rpc.ErrorResponse(s.ID, rpc.CodeInternalError, err))
		}
		return s.Respond(rpc.SuccessResponse(s.ID, v))
	}
}

type Session struct {
	srv *Server
	rpc.Request
}

func (s *Session) Respond(v any) error {
	return s.srv.send(v)
}

// Notify sends a JSON-RPC notification to the client.
func (s *Session) Notify(method string, params any) error {
	return s.srv.send(rpc.Notification{JSONRPC: rpc.Version, Method: method, Params: params})
}
