package grounding

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LSPServerSpec describes how to launch one language's stdio JSON-RPC LSP server.
type LSPServerSpec struct {
	Name        string
	Binary      string
	Args        []string
	InitOptions map[string]any
	// UntrustedSkipReason disables automatic startup on untrusted repositories
	// unless trusted mode is enabled.
	UntrustedSkipReason string
}

// LSPLocation is one resolved target file and line from an LSP response.
type LSPLocation struct {
	Path    string
	Line    int
	EndLine int
	Column  int
}

// DefaultLSPSpecs returns the built-in stdio server definitions for Go,
// TypeScript/JavaScript, Python, Java, and Ruby.
func DefaultLSPSpecs(trusted bool) map[Language]LSPServerSpec {
	javaSpec := LSPServerSpec{
		Name:   "jdtls",
		Binary: "jdtls",
		InitOptions: map[string]any{
			"settings": map[string]any{
				"java": map[string]any{
					"autobuild": map[string]any{"enabled": false},
					"import": map[string]any{
						"gradle": map[string]any{"enabled": trusted},
						"maven":  map[string]any{"enabled": trusted},
					},
				},
			},
		},
	}
	if !trusted {
		javaSpec.UntrustedSkipReason = "jdtls build-script import disabled on untrusted checkout"
	}
	return map[Language]LSPServerSpec{
		LangGo: {
			Name:   "gopls",
			Binary: "gopls",
			Args:   []string{"serve"},
		},
		LangTypeScript: {
			Name:   "typescript-language-server",
			Binary: "typescript-language-server",
			Args:   []string{"--stdio"},
		},
		LangJavaScript: {
			Name:   "typescript-language-server",
			Binary: "typescript-language-server",
			Args:   []string{"--stdio"},
		},
		LangPython: {
			Name:   "pyright-langserver",
			Binary: "pyright-langserver",
			Args:   []string{"--stdio"},
		},
		LangJava: javaSpec,
		LangRuby: {
			Name:   "solargraph",
			Binary: "solargraph",
			Args:   []string{"stdio"},
		},
	}
}

// LSPPool lazily starts at most one shared stdio LSP client per language for a
// review run and shuts them all down cleanly on Close.
type LSPPool struct {
	repoRoot     string
	initTimeout  time.Duration
	queryTimeout time.Duration
	trusted      bool
	lookPath     func(string) (string, error)
	specs        map[Language]LSPServerSpec

	mu       sync.Mutex
	clients  map[Language]*lspClient
	statuses map[Language]CheckerStatus
	closed   bool
}

// NewLSPPool constructs an LSPPool bound to repoRoot.
func NewLSPPool(repoRoot string, initTimeout, queryTimeout time.Duration, trusted bool, lookPath func(string) (string, error)) *LSPPool {
	return NewLSPPoolWithSpecs(repoRoot, initTimeout, queryTimeout, trusted, lookPath, DefaultLSPSpecs(trusted))
}

// NewLSPPoolWithSpecs constructs an LSPPool with caller-provided server specs
// so tests can attach in-process or fake stdio JSON-RPC servers.
func NewLSPPoolWithSpecs(repoRoot string, initTimeout, queryTimeout time.Duration, trusted bool, lookPath func(string) (string, error), specs map[Language]LSPServerSpec) *LSPPool {
	if initTimeout <= 0 {
		initTimeout = 15 * time.Second
	}
	if queryTimeout <= 0 {
		queryTimeout = 5 * time.Second
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	return &LSPPool{
		repoRoot:     strings.TrimSpace(repoRoot),
		initTimeout:  initTimeout,
		queryTimeout: queryTimeout,
		trusted:      trusted,
		lookPath:     lookPath,
		specs:        specs,
		clients:      map[Language]*lspClient{},
		statuses:     map[Language]CheckerStatus{},
	}
}

// Statuses returns the recorded startup status for every language attempted.
func (p *LSPPool) Statuses() []CheckerStatus {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]CheckerStatus, 0, len(p.statuses))
	for _, st := range p.statuses {
		out = append(out, st)
	}
	return out
}

// Hover queries textDocument/hover at 1-based line and column in path.
func (p *LSPPool) Hover(ctx context.Context, relPath string, line, col int, content string) (string, bool) {
	client := p.clientFor(ctx, DetectLanguage(relPath))
	if client == nil {
		return "", false
	}
	if err := client.ensureOpen(ctx, relPath, content); err != nil {
		return "", false
	}
	qCtx, cancel := context.WithTimeout(ctx, p.queryTimeout)
	defer cancel()
	text, err := client.hover(qCtx, relPath, line, col)
	if err != nil || strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}

// Definition queries textDocument/definition at 1-based line and column in path.
func (p *LSPPool) Definition(ctx context.Context, relPath string, line, col int, content string) ([]LSPLocation, bool) {
	client := p.clientFor(ctx, DetectLanguage(relPath))
	if client == nil {
		return nil, false
	}
	if err := client.ensureOpen(ctx, relPath, content); err != nil {
		return nil, false
	}
	qCtx, cancel := context.WithTimeout(ctx, p.queryTimeout)
	defer cancel()
	locs, err := client.definition(qCtx, relPath, line, col)
	if err != nil || len(locs) == 0 {
		return nil, false
	}
	return locs, true
}

// References queries textDocument/references at 1-based line and column in path.
func (p *LSPPool) References(ctx context.Context, relPath string, line, col int, content string) ([]LSPLocation, bool) {
	client := p.clientFor(ctx, DetectLanguage(relPath))
	if client == nil {
		return nil, false
	}
	if err := client.ensureOpen(ctx, relPath, content); err != nil {
		return nil, false
	}
	qCtx, cancel := context.WithTimeout(ctx, p.queryTimeout)
	defer cancel()
	locs, err := client.references(qCtx, relPath, line, col)
	if err != nil || len(locs) == 0 {
		return nil, false
	}
	return locs, true
}

// Implementation queries textDocument/implementation at 1-based line and
// column in path.
func (p *LSPPool) Implementation(ctx context.Context, relPath string, line, col int, content string) ([]LSPLocation, bool) {
	client := p.clientFor(ctx, DetectLanguage(relPath))
	if client == nil {
		return nil, false
	}
	if err := client.ensureOpen(ctx, relPath, content); err != nil {
		return nil, false
	}
	qCtx, cancel := context.WithTimeout(ctx, p.queryTimeout)
	defer cancel()
	locs, err := client.implementation(qCtx, relPath, line, col)
	if err != nil || len(locs) == 0 {
		return nil, false
	}
	return locs, true
}

// Diagnostics returns cached publishDiagnostics received for relPath, opening
// the file lazily if its language server is already running and waiting briefly
// for the initial publishDiagnostics notification.
func (p *LSPPool) Diagnostics(ctx context.Context, relPath, content string) ([]Diagnostic, Coverage) {
	lang := DetectLanguage(relPath)
	client := p.clientFor(ctx, lang)
	if client == nil {
		return nil, CoverageUnavailable
	}
	waitCh, openedNow, err := client.ensureOpenWaitDiag(ctx, relPath, content)
	if err != nil {
		return nil, CoverageUnavailable
	}
	if openedNow && waitCh != nil {
		wait := min(p.queryTimeout, 800*time.Millisecond)
		timer := time.NewTimer(wait)
		select {
		case <-waitCh:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	diags, received := client.diagnosticsStatus(relPath)
	if !received {
		return diags, CoverageUnavailable
	}
	return diags, CoverageComplete
}

// Close shuts down every started LSP server cleanly.
func (p *LSPPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	clients := make([]*lspClient, 0, len(p.clients))
	for _, c := range p.clients {
		if c != nil {
			clients = append(clients, c)
		}
	}
	p.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
}

func (p *LSPPool) clientFor(ctx context.Context, lang Language) *lspClient {
	if p == nil || lang == LangUnknown || p.repoRoot == "" {
		return nil
	}
	// Share one TypeScript/JavaScript language server instance.
	canonical := lang
	if lang == LangJavaScript {
		canonical = LangTypeScript
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	if existing, tried := p.clients[canonical]; tried {
		p.mu.Unlock()
		return existing
	}
	spec, ok := p.specs[canonical]
	if !ok {
		p.clients[canonical] = nil
		p.mu.Unlock()
		return nil
	}
	if spec.UntrustedSkipReason != "" && !p.trusted {
		p.clients[canonical] = nil
		p.statuses[canonical] = CheckerStatus{
			Name:     spec.Name,
			Language: canonical,
			Coverage: CoverageUnavailable,
			Reason:   spec.UntrustedSkipReason,
			Degraded: false,
		}
		p.mu.Unlock()
		return nil
	}
	bin, err := p.lookPath(spec.Binary)
	if err != nil {
		p.clients[canonical] = nil
		p.statuses[canonical] = CheckerStatus{
			Name:     spec.Name,
			Language: canonical,
			Coverage: CoverageUnavailable,
			Reason:   spec.Binary + " not installed on PATH",
			Degraded: false,
		}
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	specCopy := spec
	if canonical == LangTypeScript {
		if tsPath := resolveTSServerPath(p.repoRoot, bin, p.lookPath); tsPath != "" {
			opts := map[string]any{}
			for k, v := range specCopy.InitOptions {
				opts[k] = v
			}
			opts["tsserver"] = map[string]any{"path": tsPath}
			specCopy.InitOptions = opts
		}
	}
	client, startErr := startLSPClient(ctx, p.repoRoot, bin, specCopy, p.initTimeout)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		if client != nil {
			client.close()
		}
		return nil
	}
	if existing, tried := p.clients[canonical]; tried {
		if client != nil {
			client.close()
		}
		return existing
	}
	if startErr != nil {
		p.clients[canonical] = nil
		p.statuses[canonical] = CheckerStatus{
			Name:     spec.Name,
			Language: canonical,
			Coverage: CoverageUnavailable,
			Reason:   startErr.Error(),
			Degraded: true,
		}
		return nil
	}
	p.clients[canonical] = client
	p.statuses[canonical] = CheckerStatus{
		Name:     spec.Name,
		Language: canonical,
		Coverage: CoverageComplete,
	}
	return client
}

type lspClient struct {
	name     string
	repoRoot string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	writeMu  sync.Mutex
	nextID   atomic.Int64

	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse

	diagMu       sync.RWMutex
	diagnostics  map[string][]Diagnostic
	diagReceived map[string]bool
	diagWaiters  map[string]chan struct{}

	openMu sync.Mutex
	opened map[string]bool

	done   chan struct{}
	closed atomic.Bool
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

func startLSPClient(ctx context.Context, repoRoot, bin string, spec LSPServerSpec, initTimeout time.Duration) (*lspClient, error) {
	cmd := exec.Command(bin, spec.Args...)
	cmd.Dir = repoRoot
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("lsp stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", spec.Name, err)
	}

	c := &lspClient{
		name:         spec.Name,
		repoRoot:     repoRoot,
		cmd:          cmd,
		stdin:        stdin,
		pending:      map[int64]chan rpcResponse{},
		diagnostics:  map[string][]Diagnostic{},
		diagReceived: map[string]bool{},
		diagWaiters:  map[string]chan struct{}{},
		opened:       map[string]bool{},
		done:         make(chan struct{}),
	}
	go c.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, initTimeout)
	defer cancel()
	initParams := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   pathToFileURI(repoRoot),
		"capabilities": map[string]any{
			"workspace": map[string]any{
				"configuration": true,
			},
			"textDocument": map[string]any{
				"hover":              map[string]any{"contentFormat": []string{"plaintext", "markdown"}},
				"definition":         map[string]any{"linkSupport": false},
				"implementation":     map[string]any{"linkSupport": false},
				"references":         map[string]any{},
				"publishDiagnostics": map[string]any{},
			},
		},
	}
	if len(spec.InitOptions) > 0 {
		initParams["initializationOptions"] = spec.InitOptions
	}
	if _, err := c.call(initCtx, "initialize", initParams); err != nil {
		c.close()
		return nil, fmt.Errorf("initialize %s: %w", spec.Name, err)
	}
	_ = c.notify("initialized", map[string]any{})
	return c, nil
}

func (c *lspClient) readLoop(r io.Reader) {
	defer close(c.done)
	br := bufio.NewReader(r)
	for {
		payload, err := readLSPFrame(br)
		if err != nil {
			c.failPending(err)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(payload, &env); err != nil {
			continue
		}
		if env.ID != nil && env.Method == "" {
			c.pendingMu.Lock()
			ch := c.pending[*env.ID]
			delete(c.pending, *env.ID)
			c.pendingMu.Unlock()
			if ch != nil {
				var respErr error
				if env.Error != nil {
					respErr = fmt.Errorf("lsp error %d: %s", env.Error.Code, env.Error.Message)
				}
				ch <- rpcResponse{result: env.Result, err: respErr}
			}
			continue
		}
		if env.ID != nil && env.Method != "" {
			// Real LSP servers (pyright-langserver, gopls, typescript-language-server)
			// send workspace/configuration or client/registerCapability requests during
			// startup and block until the client replies.
			c.replyServerRequest(*env.ID, env.Method, env.Params)
			continue
		}
		if env.Method == "textDocument/publishDiagnostics" {
			c.recordDiagnostics(env.Params)
		}
	}
}

func (c *lspClient) replyServerRequest(id int64, method string, params json.RawMessage) {
	var result any
	if method == "workspace/configuration" {
		var cfgReq struct {
			Items []json.RawMessage `json:"items"`
		}
		if json.Unmarshal(params, &cfgReq) == nil && len(cfgReq.Items) > 0 {
			arr := make([]map[string]any, len(cfgReq.Items))
			for i := range arr {
				arr[i] = map[string]any{}
			}
			result = arr
		} else {
			result = []map[string]any{}
		}
	}
	_ = c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func readLSPFrame(br *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if key, val, ok := strings.Cut(trimmed, ":"); ok && strings.EqualFold(strings.TrimSpace(key), "Content-Length") {
			n, parseErr := strconv.Atoi(strings.TrimSpace(val))
			if parseErr == nil && n >= 0 {
				contentLength = n
			}
		}
	}
	if contentLength < 0 || contentLength > 16<<20 {
		return nil, errors.New("invalid LSP Content-Length")
	}
	buf := make([]byte, contentLength)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func (c *lspClient) failPending(err error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	for id, ch := range c.pending {
		ch <- rpcResponse{err: err}
		delete(c.pending, id)
	}
}

func (c *lspClient) writeJSON(msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(raw))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.stdin, header); err != nil {
		return err
	}
	_, err = c.stdin.Write(raw)
	return err
}

func (c *lspClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := c.writeJSON(req); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, err
	}
	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("lsp server exited")
	}
}

func (c *lspClient) notify(method string, params any) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *lspClient) ensureOpen(ctx context.Context, relPath, content string) error {
	_, _, err := c.ensureOpenWaitDiag(ctx, relPath, content)
	return err
}

func (c *lspClient) ensureOpenWaitDiag(ctx context.Context, relPath, content string) (chan struct{}, bool, error) {
	relPath = filepath.ToSlash(filepath.Clean(relPath))
	c.openMu.Lock()
	if c.opened[relPath] {
		c.openMu.Unlock()
		return nil, false, nil
	}
	c.opened[relPath] = true
	c.openMu.Unlock()

	if content == "" {
		raw, err := os.ReadFile(filepath.Join(c.repoRoot, filepath.FromSlash(relPath)))
		if err != nil {
			return nil, false, err
		}
		content = string(raw)
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}

	c.diagMu.Lock()
	waitCh, exists := c.diagWaiters[relPath]
	if !exists {
		waitCh = make(chan struct{})
		c.diagWaiters[relPath] = waitCh
	}
	c.diagMu.Unlock()

	err := c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        pathToFileURI(filepath.Join(c.repoRoot, filepath.FromSlash(relPath))),
			"languageId": string(DetectLanguage(relPath)),
			"version":    1,
			"text":       content,
		},
	})
	return waitCh, true, err
}

func (c *lspClient) hover(ctx context.Context, relPath string, line, col int) (string, error) {
	raw, err := c.call(ctx, "textDocument/hover", textDocPosition(c.repoRoot, relPath, line, col))
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return "", err
	}
	var res struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	return extractHoverContents(res.Contents), nil
}

func (c *lspClient) definition(ctx context.Context, relPath string, line, col int) ([]LSPLocation, error) {
	raw, err := c.call(ctx, "textDocument/definition", textDocPosition(c.repoRoot, relPath, line, col))
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return nil, err
	}
	return parseLSPLocations(c.repoRoot, raw), nil
}

func (c *lspClient) references(ctx context.Context, relPath string, line, col int) ([]LSPLocation, error) {
	params := textDocPosition(c.repoRoot, relPath, line, col)
	params["context"] = map[string]any{"includeDeclaration": true}
	raw, err := c.call(ctx, "textDocument/references", params)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return nil, err
	}
	return parseLSPLocations(c.repoRoot, raw), nil
}

func (c *lspClient) implementation(ctx context.Context, relPath string, line, col int) ([]LSPLocation, error) {
	raw, err := c.call(ctx, "textDocument/implementation", textDocPosition(c.repoRoot, relPath, line, col))
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		return nil, err
	}
	return parseLSPLocations(c.repoRoot, raw), nil
}

func (c *lspClient) recordDiagnostics(raw json.RawMessage) {
	var params struct {
		URI         string `json:"uri"`
		Diagnostics []struct {
			Range struct {
				Start struct {
					Line      int `json:"line"`
					Character int `json:"character"`
				} `json:"start"`
				End struct {
					Line int `json:"line"`
				} `json:"end"`
			} `json:"range"`
			Severity int    `json:"severity"`
			Code     any    `json:"code"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return
	}
	rel := fileURIToRepoPath(c.repoRoot, params.URI)
	if rel == "" {
		return
	}
	out := make([]Diagnostic, 0, len(params.Diagnostics))
	for _, d := range params.Diagnostics {
		sev := "warning"
		if d.Severity == 1 {
			sev = "error"
		} else if d.Severity >= 3 {
			sev = "info"
		}
		code := ""
		if d.Code != nil {
			code = fmt.Sprint(d.Code)
		}
		out = append(out, Diagnostic{
			Tool:     c.name,
			Path:     rel,
			Line:     d.Range.Start.Line + 1,
			EndLine:  d.Range.End.Line + 1,
			Column:   d.Range.Start.Character + 1,
			Severity: sev,
			Code:     code,
			Message:  strings.TrimSpace(d.Message),
		})
	}
	c.diagMu.Lock()
	c.diagnostics[rel] = out
	c.diagReceived[rel] = true
	if ch, ok := c.diagWaiters[rel]; ok {
		close(ch)
		delete(c.diagWaiters, rel)
	}
	c.diagMu.Unlock()
}

func (c *lspClient) diagnosticsStatus(relPath string) ([]Diagnostic, bool) {
	relPath = filepath.ToSlash(filepath.Clean(relPath))
	c.diagMu.RLock()
	defer c.diagMu.RUnlock()
	received := c.diagReceived[relPath]
	src := c.diagnostics[relPath]
	if len(src) == 0 {
		return nil, received
	}
	out := make([]Diagnostic, len(src))
	copy(out, src)
	return out, received
}

func (c *lspClient) close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = c.call(shutCtx, "shutdown", nil)
	cancel()
	_ = c.notify("exit", nil)
	_ = c.stdin.Close()

	waitDone := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		<-waitDone
	}
}

func textDocPosition(repoRoot, relPath string, line, col int) map[string]any {
	l := max(0, line-1)
	ch := max(0, col-1)
	return map[string]any{
		"textDocument": map[string]any{
			"uri": pathToFileURI(filepath.Join(repoRoot, filepath.FromSlash(relPath))),
		},
		"position": map[string]any{
			"line":      l,
			"character": ch,
		},
	}
}

func extractHoverContents(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var markup struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(raw, &markup) == nil && markup.Value != "" {
		return strings.TrimSpace(markup.Value)
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		var parts []string
		for _, item := range list {
			if s := extractHoverContents(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func parseLSPLocations(repoRoot string, raw json.RawMessage) []LSPLocation {
	type rawRange struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
		End struct {
			Line int `json:"line"`
		} `json:"end"`
	}
	type rawLoc struct {
		URI            string   `json:"uri"`
		TargetURI      string   `json:"targetUri"`
		Range          rawRange `json:"range"`
		TargetRange    rawRange `json:"targetRange"`
		TargetSelRange rawRange `json:"targetSelectionRange"`
	}
	convert := func(item rawLoc) (LSPLocation, bool) {
		uri := item.URI
		rng := item.Range
		if uri == "" {
			uri = item.TargetURI
			rng = item.TargetSelRange
			if rng.Start.Line == 0 && item.TargetRange.Start.Line > 0 {
				rng = item.TargetRange
			}
		}
		rel := fileURIToRepoPath(repoRoot, uri)
		if rel == "" {
			return LSPLocation{}, false
		}
		return LSPLocation{
			Path:    rel,
			Line:    rng.Start.Line + 1,
			EndLine: rng.End.Line + 1,
			Column:  rng.Start.Character + 1,
		}, true
	}

	var list []rawLoc
	if json.Unmarshal(raw, &list) == nil {
		out := make([]LSPLocation, 0, len(list))
		for _, item := range list {
			if loc, ok := convert(item); ok {
				out = append(out, loc)
			}
		}
		return out
	}
	var single rawLoc
	if json.Unmarshal(raw, &single) == nil {
		if loc, ok := convert(single); ok {
			return []LSPLocation{loc}
		}
	}
	return nil
}

func resolveTSServerPath(repoRoot, lspBin string, lookPath func(string) (string, error)) string {
	var candidates []string
	if repoRoot != "" {
		candidates = append(candidates, filepath.Join(repoRoot, "node_modules", "typescript", "lib", "tsserver.js"))
	}
	if lspBin != "" {
		if resolved, err := filepath.EvalSymlinks(lspBin); err == nil {
			// Resolve sibling typescript/lib/tsserver.js relative to cli.mjs.
			candidates = append(candidates,
				filepath.Join(filepath.Dir(resolved), "..", "..", "typescript", "lib", "tsserver.js"),
				filepath.Join(filepath.Dir(resolved), "..", "node_modules", "typescript", "lib", "tsserver.js"),
			)
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(lspBin), "..", "typescript", "lib", "tsserver.js"))
	}
	if lookPath != nil {
		if tscBin, err := lookPath("tsc"); err == nil && tscBin != "" {
			if resolved, err := filepath.EvalSymlinks(tscBin); err == nil {
				candidates = append(candidates, filepath.Join(filepath.Dir(resolved), "..", "lib", "tsserver.js"))
			}
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return filepath.Clean(c)
		}
	}
	return ""
}

func pathToFileURI(absPath string) string {
	clean := filepath.ToSlash(filepath.Clean(absPath))
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	return (&url.URL{Scheme: "file", Path: clean}).String()
}

func fileURIToRepoPath(repoRoot, rawURI string) string {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil || u.Scheme != "file" {
		return ""
	}
	return normalizeRepoPath(repoRoot, repoRoot, filepath.FromSlash(u.Path))
}
