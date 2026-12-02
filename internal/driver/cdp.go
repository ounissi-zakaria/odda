package driver

type CDPSession struct {
	emitters
	c    *Client
	id   int64
	ctx  int64
	page int64
	disp dispatcher
}

type sessionRef struct {
	Session int64 `json:"session"`
}

func (s *CDPSession) Send(method string, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	var r struct {
		Result map[string]any `json:"result"`
	}
	err := s.c.call("cdpSend", struct {
		Session int64          `json:"session"`
		Method  string         `json:"method"`
		Params  map[string]any `json:"params"`
	}{s.id, method, params}, &r)
	if r.Result == nil {
		r.Result = map[string]any{}
	}
	return r.Result, err
}

func (s *CDPSession) On(event string, fn func(params map[string]any)) (off func()) {
	off = s.emitters.on(event, fn)
	_ = s.c.call("cdpOn", struct {
		Session int64  `json:"session"`
		Event   string `json:"event"`
	}{s.id, event}, nil)
	return off
}

func (s *CDPSession) Detach() error {
	s.c.forgetSession(s.id)
	return s.c.call("cdpDetach", sessionRef{s.id}, nil)
}
