package aiattack

import "testing"

func TestValidateGeneratedStrategy(t *testing.T) {
	good := `{"slots":[{"slot":"32","level":1,"actions":{"AttestBeforeBroadCast":"delayWithMilliSecond:500","BlockBeforeSign":"packPooledAttest"}}]}`
	if s, e := parseStrategy(good, 32, 47, 6); e != nil || s.Category != "ai" || s.Uid == "" {
		t.Fatalf("valid strategy: %v", e)
	}
	for _, bad := range []string{
		`{}`, `{"slots":null}`, `{"slots":[{"slot":"31"}]}`, `{"slots":[{"slot":"32"},{"slot":"32"}]}`,
		`{"slots":[{"slot":"32","actions":{"AttestAfterSign":"delayWithSecond:13"}}]}`,
		`{"slots":[{"slot":"32","actions":{"AttestBeforeSign":"packPooledAttest"}}]}`,
		`{"slots":[{"slot":"32","actions":{"AttestBeforeSign":"null#exit"}}]}`,
		`{"slots":[{"slot":"32","actions":{"AttestBeforeSign":"delayWithSecond:abc"}}]}`,
		`{"slots":[]} trailing`,
	} {
		if _, e := parseStrategy(bad, 32, 47, 6); e == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, e := parseStrategy(`{"slots":[]}`, 32, 47, 6); e != nil {
		t.Fatal(e)
	}
}
