package library

import "testing"

func TestAIAndSelfishStrategiesRegisteredSeparately(t *testing.T) {
	Init()
	original, selfish := GetStrategy("ai"), GetStrategy("ai-selfish")
	if original == nil || selfish == nil {
		t.Fatal("both AI strategies must be registered")
	}
	if original.Name() != "ai" || selfish.Name() != "ai-selfish" || original == selfish {
		t.Fatal("new strategy must be selectable independently")
	}
}
