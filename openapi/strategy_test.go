package openapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tsinghua-cel/attacker-service/types"
)

type strategySink struct {
	types.ServiceBackend
	received []types.Strategy
}

func (s *strategySink) UpdateStrategy(plan types.Strategy) error {
	s.received = append(s.received, plan)
	return nil
}

func TestBackgroundStrategyPOST(t *testing.T) {
	sink := new(strategySink)
	router := gin.New()
	router.POST("/v1/update-strategy", apiHandler{backend: sink}.UpdateStrategy)
	post := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/update-strategy", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response.Code
	}
	if post(`{"category":"background",`) != http.StatusBadRequest || len(sink.received) != 0 {
		t.Fatal("malformed request reached UpdateStrategy")
	}
	if post(`{"uid":"bg","category":"background",
 "slots":[{"slot":"416","level":0,"actions":{"BlockBeforeBroadCast":"delayWithMilliSecond:1500"}},
 {"slot":"479","level":0,"actions":{"AttestBeforeBroadCast":"delayWithMilliSecond:6500"}}],
 "validator":[{"validator_index":3,"attacker_start_slot":416,"attacker_end_slot":479}]}`) != http.StatusOK || len(sink.received) != 1 {
		t.Fatal("failed to post background plan")
	}
	plan := sink.received[0]
	if plan.Category != "background" || plan.GetValidatorRole(3, 479) != types.AttackerRole ||
		plan.GetValidatorRole(3, 480) != types.NormalRole || plan.GetValidatorRole(4, 416) != types.NormalRole ||
		plan.Slots[0].Actions["BlockBeforeBroadCast"] != "delayWithMilliSecond:1500" ||
		plan.Slots[1].Actions["AttestBeforeBroadCast"] != "delayWithMilliSecond:6500" {
		t.Fatalf("incorrect plan %+v", plan)
	}
}
