package skillsmcp

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Wrap returns a transport that answers skills/list and skills/get itself and
// passes every other message to t. Use it for a server that talks over a pipe,
// where there is no HTTP layer to intercept.
func (c *Catalog) Wrap(t mcp.Transport) mcp.Transport { return wrapped{c: c, inner: t} }

type wrapped struct {
	c     *Catalog
	inner mcp.Transport
}

func (w wrapped) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := w.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &skillsConn{Connection: conn, c: w.c}, nil
}

type skillsConn struct {
	mcp.Connection
	c *Catalog
}

// Read hands the SDK every message but a skills request, which it answers on
// the same connection and then reads on past.
func (k *skillsConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	for {
		msg, err := k.Connection.Read(ctx)
		if err != nil {
			return msg, err
		}
		reply, ok := k.c.Answer(msg)
		if !ok {
			return msg, nil
		}
		if err := k.Write(ctx, reply); err != nil {
			return nil, err
		}
	}
}

// maxBody bounds what Handler reads to find a method, so a skills check is not
// a way to make the server buffer a large body.
const maxBody = 1 << 20

// Handler answers a POSTed skills/list or skills/get and passes every other
// request to next with its body intact. It is for the stateless HTTP endpoint,
// whose JSON responses it matches.
func (c *Catalog) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			http.Error(w, "request body unreadable or over 1 MiB", http.StatusRequestEntityTooLarge)
			return
		}
		if msg, err := jsonrpc.DecodeMessage(body); err == nil {
			if reply, ok := c.Answer(msg); ok {
				out, err := jsonrpc.EncodeMessage(reply)
				if err != nil {
					http.Error(w, "encode the reply", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(out)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}
