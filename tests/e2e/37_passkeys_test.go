package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/ounissi-zakaria/odda/internal/testfix"
)

func TestPasskeyRequestsRejectWithNotAllowedError(t *testing.T) {
	t.Parallel()
	h := Start(t)
	fx := testfix.FixtureSite(t, []string{"passkeys.html", "passkeys-inner.html"}, "")
	base := strings.Replace(fx.Base(), "127.0.0.1", "localhost", 1)
	bid, tid := h.OpenBrowser(base + "/passkeys.html")
	h.WaitFor(bid, tid, "window.__iframeReady === true", 5)

	if got := h.Eval(bid, tid, "await PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable()"); got != "false" {
		t.Fatalf("isUserVerifyingPlatformAuthenticatorAvailable = %q, want false", got)
	}
	if got := h.Eval(bid, tid, "await PublicKeyCredential.isConditionalMediationAvailable()"); got != "false" {
		t.Fatalf("isConditionalMediationAvailable = %q, want false", got)
	}
	if got := h.Eval(bid, tid, `
		if (typeof PublicKeyCredential.getClientCapabilities !== 'function') return 'absent';
		const c = await PublicKeyCredential.getClientCapabilities();
		return JSON.stringify([
			c.conditionalCreate,
			c.conditionalGet,
			c.hybridTransport,
			c.passkeyPlatformAuthenticator,
			c.userVerifyingPlatformAuthenticator,
		].every((v) => v === false || v === undefined));
	`); got != "absent" && got != "true" {
		t.Fatalf("getClientCapabilities = %q, want absent or true", got)
	}

	clickExpectNotAllowed := func(snap, label, marker string) string {
		t.Helper()
		ref := brPluckLabelRef(t, snap, label)
		brCallWithinOK(h, 5*time.Second, "page_click", map[string]any{"browser_id": bid, "tab_id": tid, "ref": ref})
		if got := h.WaitFor(bid, tid, marker, 5); got != "NotAllowedError" {
			t.Fatalf("%s error = %q, want NotAllowedError", label, got)
		}
		return h.PageSnapshot(bid, tid)
	}

	snap := clickExpectNotAllowed(h.PageSnapshot(bid, tid), "Sign up with passkey", "window.__createError")
	if !strings.Contains(snap, "Password signup fallback") {
		t.Fatalf("fallback missing after signup rejection: %s", snap)
	}

	snap = clickExpectNotAllowed(snap, "Sign in with passkey", "window.__getError")
	if !strings.Contains(snap, "Password signin fallback") {
		t.Fatalf("fallback missing after signin rejection: %s", snap)
	}

	clickExpectNotAllowed(snap, "Iframe passkey signin", "window.__iframeGetError")

	if got := h.Eval(bid, tid, "await navigator.credentials.get({ password: true }) === null"); got != "true" {
		t.Fatalf("non-publicKey credentials.get = %q, want true", got)
	}

	condResult := h.Eval(bid, tid, `
		const ctrl = new AbortController();
		let settled = false;
		const p = navigator.credentials.get({
			publicKey: { challenge: new Uint8Array(16), rpId: location.hostname },
			mediation: 'conditional',
			signal: ctrl.signal,
		}).then(() => { settled = true; return 'resolved'; }, (e) => { settled = true; return e.name; });
		await new Promise((r) => setTimeout(r, 100));
		const beforeAbort = settled;
		ctrl.abort();
		const afterAbort = await p;
		return JSON.stringify({ beforeAbort, afterAbort });
	`)
	if condResult != `{"beforeAbort":false,"afterAbort":"AbortError"}` {
		t.Fatalf("conditional mediation = %q", condResult)
	}
}
