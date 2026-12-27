package observation

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/tsinghua-cel/attacker-service/types"
)

// Open per event so a new experiment never reuses the previous run's file.
func AppendAttestationEvent(dir string, ev types.AttestationEvent) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "attestation-events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(ev); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
