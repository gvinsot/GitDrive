package server

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/service"
)

// recordTime bounds what the history may delay an answer.
const recordTime = 5 * time.Second

// record adds events to the history of the owner. What they tell was done, or
// refused, whatever happens here: a failure is only logged.
func (s *Server) record(ctx context.Context, events ...control.Event) {
	// Even if the client is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	if err := s.control.Record(ctx, events...); err != nil {
		s.cfg.Logger.Error("history not recorded", "error", err)
	}
}

// recordCall adds a tool call to the history: one event for each file or folder
// that it is about. code is empty if it succeeded.
func (s *Server) recordCall(ctx context.Context, conn *control.Connection, tool string, reads bool, trace *service.Trace, code string) {
	call := control.Event{Workspace: conn.Workspace, Connection: conn.ID, Action: tool, Detail: trace.Detail, Result: code, Repeats: reads}
	if len(trace.Items) == 0 {
		s.record(ctx, call)
		return
	}
	events := make([]control.Event, len(trace.Items))
	for i, it := range trace.Items {
		e := call
		e.Path, e.Target = it.Path, it.Target
		if code == "" && it.Status != service.StatusMoved {
			e.Result = it.Status
		}
		events[i] = e
	}
	s.record(ctx, events...)
}

// recordClient adds to the history the clients that start using a connection.
// Their name is what they claim.
func (s *Server) recordClient(conn *control.Connection) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			var client *mcp.Implementation
			switch r := req.(type) {
			case *mcp.ServerRequest[*mcp.InitializeParams]:
				client = r.Params.ClientInfo
			case *mcp.ServerRequest[*mcp.DiscoverParams]:
				client = r.ClientInfo()
			default:
				return res, nil
			}
			e := control.Event{Workspace: conn.Workspace, Connection: conn.ID, Action: control.ActionConnect, Repeats: true}
			if client != nil {
				e.Detail = client.Name + " " + client.Version
			}
			s.record(ctx, e)
			return res, nil
		}
	}
}

// recordClosed adds to the history the use of a revoked or expired connection.
// Unknown tokens leave no trace: strangers must not fill the history.
func (s *Server) recordClosed(ctx context.Context, token string) {
	if c, err := s.control.Closed(ctx, token); err == nil {
		s.record(ctx, control.Event{Workspace: c.Workspace, Connection: c.ID, Action: control.ActionConnect, Result: control.Refused, Repeats: true})
	}
}

// runHistory forgets old events until the context ends.
func (s *Server) runHistory(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := s.control.PurgeEvents(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("history not purged", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
