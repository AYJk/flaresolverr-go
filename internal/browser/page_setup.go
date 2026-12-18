package browser

import (
	"fmt"
	"os"

	"github.com/go-rod/rod"
	"github.com/go-rod/stealth"
	"github.com/rs/zerolog/log"
)

// Default and low-memory viewports applied to pages, matching the configured
// Xvfb screen and Chromium --window-size dimensions.
const (
	DefaultViewportWidth    = 1920
	DefaultViewportHeight   = 1080
	LowMemoryViewportWidth  = 1280
	LowMemoryViewportHeight = 720
)

// go-rod/stealth replaces navigator.languages with a fixed ['en-US', 'en'].
// Chrome's own value follows the configured language list, as the
// Accept-Language header does, so the fixed one contradicts the header for any
// other language. These two scripts run either side of go-rod/stealth: the
// first keeps Chrome's own property, the second puts it back. The holder
// property exists only between the two, before any page script runs.
const (
	keepNativeLanguagesScript = `(() => {
  try {
    const d = Object.getOwnPropertyDescriptor(Navigator.prototype, 'languages');
    if (d) Object.defineProperty(window, '__nativeLanguages', { value: d, configurable: true });
  } catch (e) {}
})();`

	restoreNativeLanguagesScript = `(() => {
  try {
    const d = window.__nativeLanguages;
    delete window.__nativeLanguages;
    if (d) Object.defineProperty(Navigator.prototype, 'languages', d);
  } catch (e) {}
})();`
)

// PageSetup holds the per-request values PreparePage applies to a page.
type PageSetup struct {
	// UserAgent is sent as the User-Agent header and reported by
	// navigator.userAgent. Empty leaves the browser's own value.
	UserAgent string

	// AcceptLanguages is the plain language list ("fr-FR,fr,en") behind the
	// Accept-Language header and navigator.languages. Empty means
	// DefaultAcceptLanguages.
	AcceptLanguages string

	// Timezone is an IANA timezone ID applied through CDP. Empty leaves the
	// browser's own timezone.
	Timezone string

	// LowMemoryMode selects the compact 1280x720 viewport so CDP emulation
	// matches the 1280x720 Xvfb screen and --window-size in LOW_MEMORY_MODE.
	LowMemoryMode bool

	// ViewportWidth and ViewportHeight optionally override the default viewport
	// dimensions when both are positive.
	ViewportWidth  int
	ViewportHeight int
}

func (s PageSetup) viewportDimensions() (int, int) {
	if s.ViewportWidth > 0 && s.ViewportHeight > 0 {
		return s.ViewportWidth, s.ViewportHeight
	}
	if s.LowMemoryMode {
		return LowMemoryViewportWidth, LowMemoryViewportHeight
	}
	return DefaultViewportWidth, DefaultViewportHeight
}

// PreparePage applies the anti-detection setup to a blank page, before its
// first navigation. Stateless GET, stateless POST and session requests all go
// through it, so a site sees the same browser whichever way it is reached:
//
//  1. go-rod/stealth, registered to run at the start of every new document,
//     with navigator.languages left as Chrome reports it
//  2. the gate-2 corrections (WebGL renderer and screen geometry)
//  3. the timezone, through CDP
//  4. the user agent, with its client hints, platform and language list
//  5. the viewport
//
// Only a failure to register go-rod/stealth is returned: without it the page
// is trivially detected. The remaining steps log a warning and continue.
// minimalStealthScript is the EXP_MINIMAL_STEALTH path: the smallest patch set
// that hides the CDP automation flag, with Function.prototype.toString masked
// so the patch itself is not readable. It deliberately leaves navigator
// plugins, languages, chrome.* and WebGL exactly as the real browser reports
// them, matching the stock chromedriver control that passes Cloudflare.
const minimalStealthScript = `(() => {
  try {
    const nativeToString = Function.prototype.toString;
    const masked = new WeakSet();
    const toStringWrapper = function toString() {
      if (masked.has(this)) {
        return 'function ' + (this.name || '') + '() { [native code] }';
      }
      return nativeToString.call(this);
    };
    masked.add(toStringWrapper);
    Object.defineProperty(Function.prototype, 'toString', {
      value: toStringWrapper, writable: true, configurable: true
    });
    const getter = function webdriver() { return false; };
    masked.add(getter);
    Object.defineProperty(Navigator.prototype, 'webdriver', {
      get: getter, configurable: true
    });
  } catch (e) {}
})();`

func PreparePage(page *rod.Page, setup PageSetup) error {
	if os.Getenv("EXP_MINIMAL_STEALTH") == "1" {
		if _, err := page.EvalOnNewDocument(minimalStealthScript); err != nil {
			return fmt.Errorf("failed to register minimal stealth script: %w", err)
		}
	} else {
		if _, err := page.EvalOnNewDocument(keepNativeLanguagesScript); err != nil {
			log.Warn().Err(err).Msg("Failed to register navigator.languages script")
		}
		if _, err := page.EvalOnNewDocument(stealth.JS); err != nil {
			return fmt.Errorf("failed to register stealth script: %w", err)
		}
		if _, err := page.EvalOnNewDocument(restoreNativeLanguagesScript); err != nil {
			log.Warn().Err(err).Msg("Failed to register navigator.languages script")
		}
	}

	if setup.Timezone != "" {
		if err := ApplyTimezoneOverride(page, setup.Timezone); err != nil {
			log.Warn().Err(err).Str("timezone", setup.Timezone).Msg("Failed to apply timezone override")
		}
	}

	if setup.UserAgent != "" {
		if err := SetUserAgent(page, setup.UserAgent, setup.AcceptLanguages); err != nil {
			log.Warn().Err(err).Msg("Failed to set user agent")
		}
	}

	vpWidth, vpHeight := setup.viewportDimensions()
	if err := SetViewport(page, vpWidth, vpHeight); err != nil {
		log.Warn().Err(err).Msg("Failed to set viewport")
	}

	return nil
}
