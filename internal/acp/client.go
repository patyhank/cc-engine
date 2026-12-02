package acp

import (
	"context"
	"errors"
)

// Client is the typed agent-facing API over a Conn.
type Client struct {
	conn *Conn
	Caps AgentCapabilities
	Info *Implementation
	Auth []AuthMethod
}

// NewClient wraps conn (Serve must be running).
func NewClient(conn *Conn) *Client { return &Client{conn: conn} }

// Conn returns the underlying connection.
func (c *Client) Conn() *Conn { return c.conn }

// Initialize negotiates the protocol and advertises cc-engine's capabilities:
// text file read/write and terminals.
func (c *Client) Initialize(ctx context.Context, version string) error {
	if version == "" {
		version = "dev"
	}
	req := InitializeRequest{
		ProtocolVersion: ProtocolVersion,
		ClientCapabilities: ClientCapabilities{
			FS:       FSCapabilities{ReadTextFile: true, WriteTextFile: true},
			Terminal: true,
		},
		ClientInfo: &Implementation{Name: "cc-engine", Title: "cc-engine", Version: version},
	}
	var resp InitializeResponse
	if err := c.conn.Call(ctx, MInitialize, req, &resp); err != nil {
		return err
	}
	if resp.ProtocolVersion > ProtocolVersion {
		return errors.New("acp: agent requires a newer protocol version")
	}
	c.Caps, c.Info, c.Auth = resp.AgentCapabilities, resp.AgentInfo, resp.AuthMethods
	return nil
}

// Authenticate selects one of the advertised auth methods.
func (c *Client) Authenticate(ctx context.Context, methodID string) error {
	return c.conn.Call(ctx, MAuthenticate, map[string]string{"methodId": methodID}, nil)
}

// NewSession creates a session. servers are injected here, so no agent config
// file is ever written.
func (c *Client) NewSession(ctx context.Context, cwd string, extra []string, servers []McpServer) (SessionSetup, error) {
	if servers == nil {
		servers = []McpServer{}
	}
	req := NewSessionRequest{Cwd: cwd, McpServers: servers}
	if len(c.Caps.SessionCapabilities.AdditionalDirectories) > 0 {
		req.AdditionalDirectories = extra
	}
	var resp SessionSetup
	err := c.conn.Call(ctx, MSessionNew, req, &resp)
	return resp, err
}

// SupportsAdditionalDirs reports the additionalDirectories session capability.
func (c *Client) SupportsAdditionalDirs() bool {
	return len(c.Caps.SessionCapabilities.AdditionalDirectories) > 0
}

// LoadSession resumes a session; the agent replays history as session/update
// notifications before the call returns. Requires the loadSession capability.
func (c *Client) LoadSession(ctx context.Context, id, cwd string, extra []string, servers []McpServer) (SessionSetup, error) {
	if !c.Caps.LoadSession {
		return SessionSetup{}, errors.New("acp: agent cannot load sessions")
	}
	if servers == nil {
		servers = []McpServer{}
	}
	req := LoadSessionRequest{SessionID: id, Cwd: cwd, McpServers: servers}
	if c.SupportsAdditionalDirs() {
		req.AdditionalDirectories = extra
	}
	var resp SessionSetup
	err := c.conn.Call(ctx, MSessionLoad, req, &resp)
	resp.SessionID = id
	return resp, err
}

// Prompt runs one turn and returns when the agent stops.
func (c *Client) Prompt(ctx context.Context, id string, blocks []ContentBlock) (PromptResponse, error) {
	var resp PromptResponse
	err := c.conn.Call(ctx, MSessionPrompt, PromptRequest{SessionID: id, Prompt: blocks}, &resp)
	return resp, err
}

// Cancel asks the agent to stop the current turn (the prompt call then
// returns stopReason "cancelled").
func (c *Client) Cancel(id string) error {
	return c.conn.Notify(MSessionCancel, map[string]string{"sessionId": id})
}

// SetMode switches the session mode.
func (c *Client) SetMode(ctx context.Context, id, mode string) error {
	return c.conn.Call(ctx, MSessionSetMode, map[string]string{"sessionId": id, "modeId": mode}, nil)
}

// SetConfig sets a select/boolean config option and returns the new state.
func (c *Client) SetConfig(ctx context.Context, id, option string, value any) ([]ConfigOption, error) {
	var resp struct {
		ConfigOptions []ConfigOption `json:"configOptions"`
	}
	p := map[string]any{"sessionId": id, "configId": option, "value": value}
	if _, ok := value.(bool); ok {
		p["type"] = "boolean"
	}
	err := c.conn.Call(ctx, MSessionSetConfig, p, &resp)
	return resp.ConfigOptions, err
}

// SetModel uses the unstable session/set_model.
func (c *Client) SetModel(ctx context.Context, id, model string) error {
	return c.conn.Call(ctx, MSessionSetModel, map[string]string{"sessionId": id, "modelId": model}, nil)
}
