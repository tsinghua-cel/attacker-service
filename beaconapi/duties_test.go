package beaconapi

import (
	"context"
	"reflect"
	"testing"

	eth2client "github.com/attestantio/go-eth2-client"
	"github.com/attestantio/go-eth2-client/api"
	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/spec/phase0"
)

type dutiesService struct {
	eth2client.Service
	eth2client.BeaconBlockHeadersProvider
	requestedEpoch   phase0.Epoch
	requestedIndices []phase0.ValidatorIndex
}

func (s *dutiesService) BeaconBlockHeader(context.Context, *api.BeaconBlockHeaderOpts) (*api.Response[*apiv1.BeaconBlockHeader], error) {
	return &api.Response[*apiv1.BeaconBlockHeader]{Data: &apiv1.BeaconBlockHeader{
		Header: &phase0.SignedBeaconBlockHeader{Message: &phase0.BeaconBlockHeader{Slot: 40}},
	}}, nil
}

func (s *dutiesService) AttesterDuties(_ context.Context, opts *api.AttesterDutiesOpts) (*api.Response[[]*apiv1.AttesterDuty], error) {
	s.requestedEpoch = opts.Epoch
	s.requestedIndices = append([]phase0.ValidatorIndex(nil), opts.Indices...)
	return &api.Response[[]*apiv1.AttesterDuty]{Data: []*apiv1.AttesterDuty{}}, nil
}

func TestEpochAttesterDutiesUseActualValidatorSet(t *testing.T) {
	for _, next := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "next"}[next], func(t *testing.T) {
			service := &dutiesService{}
			client := NewBeaconGwClient("")
			client.service = service
			client.config[SLOTS_PER_EPOCH] = "16"
			client.cache.Add(validatorListCacheKey, make([]*phase0.Validator, 16))
			var err error
			wantEpoch := phase0.Epoch(2)
			if next {
				_, err = client.GetNextEpochAttestDuties()
				wantEpoch++
			} else {
				_, err = client.GetCurrentEpochAttestDuties()
			}
			if err != nil {
				t.Fatal(err)
			}
			wantIndices := make([]phase0.ValidatorIndex, 16)
			for i := range wantIndices {
				wantIndices[i] = phase0.ValidatorIndex(i)
			}
			if service.requestedEpoch != wantEpoch || !reflect.DeepEqual(service.requestedIndices, wantIndices) {
				t.Fatalf("requested epoch %d indices %v; want epoch %d indices %v", service.requestedEpoch, service.requestedIndices, wantEpoch, wantIndices)
			}
		})
	}
}

func TestAttesterDutiesPreserveExplicitIndices(t *testing.T) {
	service := &dutiesService{}
	client := NewBeaconGwClient("")
	client.service = service
	if _, err := client.GetAttesterDuties(2, []int{3, 9}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(service.requestedIndices, []phase0.ValidatorIndex{3, 9}) {
		t.Fatalf("unexpected validator indices: %v", service.requestedIndices)
	}
}
