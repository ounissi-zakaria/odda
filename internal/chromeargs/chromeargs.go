package chromeargs

import (
	"os"
	"strconv"
	"strings"

	"github.com/ounissi-zakaria/odda/internal/display"
)

var disabledFeatures = []string{
	"AvoidUnnecessaryBeforeUnloadCheckSync",
	"BoundaryEventDispatchTracksNodeRemoval",
	"DestroyProfileOnBrowserClose",
	"DialMediaRouteProvider",
	"GlobalMediaControls",
	"HttpsUpgrades",
	"LensOverlay",
	"MediaRouter",
	"PaintHolding",
	"ThirdPartyStoragePartitioning",
	"BlockOriginHeaderModificationOnRedirect",
	"Translate",
	"AutoDeElevate",
	"OptimizationHints",
	"msForceBrowserSignIn",
	"msEdgeUpdateLaunchServicesPreferredVersion",
}

var modelStoreFeatures = []string{
	"OptimizationGuide",
	"OptimizationGuideOnDeviceModel",
	"OptimizationGuideModelExecution",
	"OptimizationGuideModelsManifest",
	"OptimizationGuidePrediction",
}

func disableFeaturesValue() string {
	return strings.Join(append(append([]string{}, disabledFeatures...), modelStoreFeatures...), ",")
}

func enableFeaturesValue() string {
	if os.Getenv("PLAYWRIGHT_LEGACY_SCREENSHOT") != "" {
		return ""
	}
	return "--enable-features=CDPScreenshotNewSurface"
}

var chromiumSwitches = []string{
	"--disable-field-trial-config",
	"--disable-background-networking",
	"--disable-background-timer-throttling",
	"--disable-backgrounding-occluded-windows",
	"--disable-breakpad",
	"--no-default-browser-check",
	"--disable-dev-shm-usage",
	"--disable-edgeupdater",
	"--disable-hang-monitor",
	"--disable-prompt-on-repost",
	"--disable-renderer-backgrounding",
	"--disable-updater-scheduler",
	"--force-color-profile=srgb",
	"--no-first-run",
	"--no-service-autorun",
	"--export-tagged-pdf",
	"--disable-search-engine-choice-screen",
	"--edge-skip-compat-layer-relaunch",
	"--disable-infobars",
	"--disable-blink-features=AutomationControlled",
	"--disable-sync",
}

// See ADR-0040, ADR-0059.
func Build(userDataDir, proxyURL, caSPKI string) []string {
	// See ADR-0047.
	switches := append(append([]string{}, chromiumSwitches...), "--disable-features="+disableFeaturesValue())
	if enabled := enableFeaturesValue(); enabled != "" {
		switches = append(switches, enabled)
	}
	switches = append(switches,
		"--window-position=0,0",
		"--window-size="+strconv.Itoa(display.ScreenWidth)+","+strconv.Itoa(display.ScreenHeight),
		"--no-sandbox",
	)
	switches = append(switches, "--user-data-dir="+userDataDir)
	if proxyURL != "" {
		switches = append(switches, "--proxy-server="+proxyURL, "--proxy-bypass-list=<-loopback>", "--ignore-certificate-errors-spki-list="+caSPKI)
	}
	return append(switches, "--remote-debugging-pipe", "--enable-unsafe-extension-debugging", "about:blank")
}
