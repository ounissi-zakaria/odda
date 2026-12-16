// See ADR-0018, ADR-0050, ADR-0041.
package exchange

import (
	"time"

	"github.com/ounissi-zakaria/odda/internal/httpx"
)

type Exchange struct {
	ID         int64
	Request    *httpx.Request
	Response   *httpx.Response
	BrowserID  *string
	Scheme     string
	Metadata   map[string]any
	ClientAddr string
	ServerAddr string
	Err        error
	WS         bool
	Ignored    bool
	FlowID     string
	StartTime  time.Time
}

type WSMessage struct {
	From    string
	Opcode  string
	Content string
}
