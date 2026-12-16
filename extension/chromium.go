package extension

import "encoding/json"

// A public development key stabilizes the unpacked ID across temporary paths.
// No signing key is stored or needed. Production hosts do not trust this ID.
const diagnosticKey = "MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAxJ7qe0EUCdjTFrkFaqy7y5KsQ1Wa9rq9TUmLc+sJolZbU9rgz3wVExeO/Ttvp0JHzcMU+rV2TBjzqi8vPxydosWYZ7VL0xfrBlWk38PSGw9Pr9zTN69kRTvKzIj1btnrPpQl6o8m11uHMP9RJF7hlWz0V74p2IBMe4JLmQuqDaOapeB/hrsgDaKSC5plzA6O6SrbM3p2KQT1PAK/MggeLu0x8sWDivi7xrL0r2YdoFVfWfJE6jrJWuLo2ZB1gxQ7cnH6T+YPUbjgHEVyyEmlEm6w0oYzveP5InNuOoXgURtW7Kq+Wsb2Q+XquARaQ+LhPeixdfyChjbtjAIyuAI9SQIDAQAB"

// Carry only shared metadata from the Firefox template. A new Firefox
// permission must never silently become a Chromium permission.
func diagnosticManifest(template []byte) ([]byte, error) {
	var base struct {
		Name, Version string
		Icons         map[string]string
	}
	if err := json.Unmarshal(template, &base); err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{
		"manifest_version": 3, "minimum_chrome_version": "148", "key": diagnosticKey,
		"name": base.Name, "version": base.Version, "icons": base.Icons,
		"description":      "Unpacked Talaria diagnostic for the isolated loopback test fixture only.",
		"background":       map[string]string{"service_worker": "worker.js"},
		"action":           map[string]string{"default_title": base.Name},
		"permissions":      []string{"nativeMessaging", "tabs", "tabGroups", "scripting", "storage", "declarativeNetRequest"},
		"host_permissions": []string{"http://127.0.0.1/*"},
	}, "", "  ")
}
