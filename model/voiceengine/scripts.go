// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package voiceengine

import (
	_ "embed"
	"os"
	"path/filepath"
)

//go:embed assets/model_fetch.py
var modelFetchScript []byte

//go:embed assets/cosyvoice_worker.py
var cosyVoiceWorkerScript []byte

//go:embed assets/seedvc_worker.py
var seedVCWorkerScript []byte

func writeEmbeddedScript(dir, name string, content []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(dir, name)
	if err := os.WriteFile(target, content, 0o755); err != nil {
		return "", err
	}
	return target, nil
}
