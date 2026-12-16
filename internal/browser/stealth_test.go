package browser

import (
	"strings"
	"testing"
)

// TestApplyGate2CorrectionsIsNoOp guards against reintroducing non-standard
// prototype-tampering hooks (window.__gate2Applied / synthetic screen geometry).
func TestApplyGate2CorrectionsIsNoOp(t *testing.T) {
	if err := ApplyGate2Corrections(nil); err != nil {
		t.Fatalf("ApplyGate2Corrections(nil) = %v, want nil", err)
	}
	if strings.Contains(stealthScript, "__gate2Applied") {
		t.Error("stealthScript must not inject __gate2Applied prototype hooks")
	}
}

// TestStealthScriptDoesNotPatchTimezone guards against reintroducing a
// JavaScript timezone patch. The timezone is set natively via CDP; a JS patch
// overrides that (ignoring a session's requested timezone) and cannot keep
// getTimezoneOffset consistent with Intl across daylight-saving changes.
func TestStealthScriptDoesNotPatchTimezone(t *testing.T) {
	for _, forbidden := range []string{
		"Date.prototype.getTimezoneOffset =",
		"window.Intl.DateTimeFormat =",
		"__stealthTimezone",
	} {
		if strings.Contains(stealthScript, forbidden) {
			t.Errorf("stealth script contains %q: the timezone must only be set via CDP", forbidden)
		}
	}
}
