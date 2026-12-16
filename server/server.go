package server

import (
	"context"
	"errors"
	"fmt"
	apiv1 "github.com/attestantio/go-eth2-client/api/v1"
	"github.com/attestantio/go-eth2-client/spec"
	common2 "github.com/ethereum/go-ethereum/common"
	ethtype "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/golang/groupcache/lru"
	"github.com/prysmaticlabs/prysm/v5/consensus-types/primitives"
	ethpb "github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1"
	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/beaconapi"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/config"
	"github.com/tsinghua-cel/attacker-service/dbmodel"
	"github.com/tsinghua-cel/attacker-service/feedback"
	"github.com/tsinghua-cel/attacker-service/generator"
	"github.com/tsinghua-cel/attacker-service/generator/utils"
	"github.com/tsinghua-cel/attacker-service/openapi"
	"github.com/tsinghua-cel/attacker-service/rpc"
	"github.com/tsinghua-cel/attacker-service/server/apis"
	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
	"math/big"
	"strconv"
	"sync"
	"time"
)

type validatorKeysInfo struct {
	index   int
	private string
}

type Server struct {
	strategyMu        sync.RWMutex
	updateMu          sync.Mutex
	cacheMu           sync.Mutex
	aiMu              sync.RWMutex
	aiStatus          types.AIStatus
	observer          observationCollector
	config            *config.Config
	rpcAPIs           []rpc.API   // List of APIs currently provided by the node
	http              *httpServer //
	strategy          *types.Strategy
	internal          []*slotstrategy.InternalSlotStrategy
	execClient        *ethclient.Client
	beaconClient      *beaconapi.BeaconGwClient
	honestBeacon      *beaconapi.BeaconGwClient
	strategyGenerator *generator.Generator

	validatorSetInfo *types.ValidatorDataSet
	mux              sync.Mutex
	attestpool       map[uint64]map[string]*ethpb.Attestation
	openApi          *openapi.OpenAPI
	cache            *lru.Cache
	hotdata          map[string]interface{}

	feedBacker      *feedback.Feedback
	historyStrategy *lru.Cache
	minMaliciousIdx int
	maxMaliciousIdx int

	validatorsKeysCache map[string]validatorKeysInfo
}

func (n *Server) GetBlockBySlot(slot uint64) (interface{}, error) {
	return n.beaconClient.GetDenebBlockBySlot(slot)
}

func (n *Server) GetLatestBeaconHeader() (types.BeaconHeaderInfo, error) {
	return n.beaconClient.GetLatestBeaconHeader()
}

func NewServer(conf *config.Config, param types.StrategyGeneratorParam) *Server {
	s := &Server{}
	s.minMaliciousIdx = param.MinMaliciousIdx
	s.maxMaliciousIdx = param.MaxMaliciousIdx
	s.cache = lru.New(10000)
	s.historyStrategy = lru.New(10000)
	s.config = conf
	s.rpcAPIs = apis.GetAPIs(s)
	client, err := ethclient.Dial(conf.ExecuteRpc)
	if err != nil {
		panic(fmt.Sprintf("dial execute failed with err:%v", err))
	}
	s.execClient = client
	s.beaconClient = beaconapi.NewBeaconGwClient(conf.BeaconRpc)
	s.honestBeacon = beaconapi.NewBeaconGwClient(conf.HonestBeaconRpc)
	s.http = newHTTPServer(log.WithField("module", "server"), rpc.DefaultHTTPTimeouts)
	s.openApi = openapi.NewOpenAPI(s, conf)
	s.strategyGenerator = generator.NewGenerator(s, param)
	s.strategy = &types.Strategy{
		Slots:      make([]types.SlotStrategy, 0),
		Validators: make([]types.ValidatorStrategy, 0),
	}
	s.internal = make([]*slotstrategy.InternalSlotStrategy, 0)

	s.validatorSetInfo = types.NewValidatorSet()
	s.attestpool = make(map[uint64]map[string]*ethpb.Attestation)
	s.hotdata = make(map[string]interface{})
	s.feedBacker = feedback.NewFeedback(s)
	return s
}

// startRPC is a helper method to configure all the various RPC endpoints during node
// startup. It's not meant to be called at any time afterwards as it makes certain
// assumptions about the state of the node.
func (n *Server) startRPC() error {
	// Filter out personal api
	var (
		servers []*httpServer
	)

	rpcConfig := rpcEndpointConfig{
		batchItemLimit:         config.APIBatchItemLimit,
		batchResponseSizeLimit: config.APIBatchResponseSizeLimit,
	}

	initHttp := func(server *httpServer, port int) error {
		if err := server.setListenAddr("0.0.0.0", port); err != nil {
			return err
		}
		if err := server.enableRPC(n.rpcAPIs, httpConfig{
			CorsAllowedOrigins: config.DefaultCors,
			Vhosts:             config.DefaultVhosts,
			Modules:            config.DefaultModules,
			prefix:             config.DefaultPrefix,
			rpcEndpointConfig:  rpcConfig,
		}); err != nil {
			return err
		}
		servers = append(servers, server)
		return nil
	}

	// Set up HTTP.
	// Configure legacy unauthenticated HTTP.
	if err := initHttp(n.http, n.config.RpcPort); err != nil {
		return err
	}

	// Start the servers
	for _, server := range servers {
		if err := server.start(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) monitorEvent() {
	ticker := time.NewTicker(time.Minute * 2)
	defer ticker.Stop()
	totalReorgDepth := uint64(0)

	handler := func(ch chan *apiv1.ChainReorgEvent) {
		for {
			select {
			case reorg := <-ch:
				log.WithFields(log.Fields{
					"slot":            reorg.Slot,
					"depth":           reorg.Depth,
					"totalReorgDepth": totalReorgDepth,
				}).Info("reorg event")
				totalReorgDepth += reorg.Depth
				ev := types.ReorgEvent{
					Epoch:        int64(reorg.Epoch),
					Slot:         int64(reorg.Slot),
					Depth:        int64(reorg.Depth),
					OldHeadState: reorg.OldHeadState.String(),
					NewHeadState: reorg.NewHeadState.String(),
				}
				if oldHeader, err := s.honestBeacon.GetBlockHeaderById(reorg.OldHeadBlock.String()); err == nil {
					ev.OldBlockSlot = int64(oldHeader.Header.Message.Slot)
					ev.OldBlockProposerIndex = int64(oldHeader.Header.Message.ProposerIndex)
				}
				if newHeader, err := s.honestBeacon.GetBlockHeaderById(reorg.NewHeadBlock.String()); err == nil {
					ev.NewBlockSlot = int64(newHeader.Header.Message.Slot)
					ev.NewBlockProposerIndex = int64(newHeader.Header.Message.ProposerIndex)
				}
				dbmodel.InsertNewReorg(ev)
			}
		}
	}

	for {
		select {
		case <-ticker.C:
			eventCh := s.honestBeacon.MonitorReorgEvent()
			if eventCh != nil {
				go handler(eventCh)
				ticker.Reset(time.Hour * 256)
			} else {
				ticker.Reset(time.Minute)
			}
		}
	}

}

func (s *Server) monitorDuties() {
	ticker := time.NewTicker(time.Millisecond * 100)
	defer ticker.Stop()

	dutyTicker := time.NewTicker(time.Minute)
	defer dutyTicker.Stop()

	slotsPerEpoch := int64(s.GetSlotsPerEpoch())
	dumped := make(map[int64]bool)

	for {
		select {

		case <-dutyTicker.C:
			header, err := s.honestBeacon.GetLatestBeaconHeader()
			if err != nil {
				log.WithError(err).Debug("duty ticker get latest beacon header failed")
				continue
			}
			curSlot, _ := strconv.ParseInt(header.Header.Message.Slot, 10, 64)
			curEpoch := curSlot / slotsPerEpoch
			nextEpoch := curEpoch + 1
			if curEpoch == 0 && dumped[curEpoch] == false {
				//
				if err := s.dumpDuties(curEpoch); err == nil {
					dumped[curEpoch] = true
				}
			}
			if dumped[nextEpoch] == false {
				if err := s.dumpDuties(nextEpoch); err == nil {
					dumped[nextEpoch] = true
				}
			}

		case <-ticker.C:
			curDuties, err := s.honestBeacon.GetCurrentEpochAttestDuties()
			if err != nil {
				continue
			}
			for _, duty := range curDuties {
				if idx, err := strconv.Atoi(duty.ValidatorIndex); err == nil {
					s.validatorSetInfo.AddValidator(idx, duty.Pubkey)
				}
			}
			nextDuties, _ := s.honestBeacon.GetNextEpochAttestDuties()
			for _, duty := range nextDuties {
				if idx, err := strconv.Atoi(duty.ValidatorIndex); err == nil {
					s.validatorSetInfo.AddValidator(idx, duty.Pubkey)
				}
			}

			ticker.Reset(time.Second * 2)

		}
	}
}

func (s *Server) Start() {
	s.initTools()
	s.startObservations()
	// start RPC endpoints
	err := s.startRPC()
	if err != nil {
		s.stopRPC()
	}
	s.openApi.Start()
	// start strategy generator
	s.strategyGenerator.Start()
	// start collect duties info.
	go s.monitorDuties()
	go s.monitorEvent()
	if s.config.EnableFeedback {
		s.feedBacker.Start()
		go s.HandleEndStrategy()
	}
}

func (s *Server) initTools() {
	init := false
	//{
	//	init = true
	//	common.InitSlotTool(3, int64(32), time.Now().Unix())
	//}
	for !init {
		slotPerEpoch, _ := s.honestBeacon.GetIntConfig(beaconapi.SLOTS_PER_EPOCH)
		interval, _ := s.honestBeacon.GetIntConfig(beaconapi.SECONDS_PER_SLOT)
		genesis, err := s.honestBeacon.GetGenesis()
		if slotPerEpoch == 0 || interval == 0 || err != nil {
			log.WithError(err).Error("initTools get genesis failed, retry")
			time.Sleep(time.Second)
			continue
		} else {
			common.InitSlotTool(interval, int64(slotPerEpoch), genesis.GenesisTime.Unix())
			init = true
			log.WithField("interval", interval).Info("init tool finished")
		}
	}
}

func (s *Server) stopRPC() {
	s.http.stop()
}

// implement service backend

func (s *Server) GetBlockHeight() (uint64, error) {
	return s.execClient.BlockNumber(context.Background())
}

func (s *Server) GetBlockByNumber(number *big.Int) (*ethtype.Block, error) {
	return s.execClient.BlockByNumber(context.Background(), number)
}

func (s *Server) GetHeightByNumber(number *big.Int) (*ethtype.Header, error) {
	return s.execClient.HeaderByNumber(context.Background(), number)
}

func (s *Server) GetStrategy() *types.Strategy {
	s.strategyMu.RLock()
	defer s.strategyMu.RUnlock()
	return cloneStrategy(s.strategy)
}

func (s *Server) GetValidatorRoleByPubkey(slot int, pubkey string) types.RoleType {
	if val := s.validatorSetInfo.GetValidatorByPubkey(pubkey); val != nil {
		return s.GetValidatorRole(slot, int(val.Index))
	} else {
		return types.NormalRole
	}
}

func (s *Server) GetCurrentEpochProposeDuties() ([]types.ProposerDuty, error) {
	return s.honestBeacon.GetCurrentEpochProposerDuties()
}

func (s *Server) GetCurrentEpochAttestDuties() ([]types.AttestDuty, error) {
	return s.honestBeacon.GetCurrentEpochAttestDuties()
}

func (s *Server) GetSlotsPerEpoch() int {
	count, err := s.honestBeacon.GetIntConfig(beaconapi.SLOTS_PER_EPOCH)
	if err != nil {
		return 6
	}
	return count
}

func (s *Server) GetIntervalPerSlot() int {
	interval, _ := s.honestBeacon.GetIntConfig(beaconapi.SECONDS_PER_SLOT)
	return interval
}

func (s *Server) AddSignedAttestation(slot uint64, pubkey string, attestation *ethpb.Attestation) {
	s.validatorSetInfo.AddSignedAttestation(slot, pubkey, attestation)
}

func (s *Server) AddAttestToPool(slot uint64, pubkey string, attestation *ethpb.Attestation) {
	s.addAttest(attestation)
}

func (s *Server) addAttest(attestation *ethpb.Attestation) {
	s.mux.Lock()
	defer s.mux.Unlock()
	slot := uint64(attestation.Data.Slot)
	sigHash := common2.BytesToHash(attestation.Signature)
	if _, ok := s.attestpool[slot]; !ok {
		s.attestpool[slot] = make(map[string]*ethpb.Attestation)
	}
	s.attestpool[slot][sigHash.String()] = attestation
}

func (s *Server) GetAttestPool() map[uint64]map[string]*ethpb.Attestation {
	// copy
	s.mux.Lock()
	defer s.mux.Unlock()
	data := make(map[uint64]map[string]*ethpb.Attestation)
	for k, v := range s.attestpool {
		data[k] = make(map[string]*ethpb.Attestation)
		for k1, v1 := range v {
			data[k][k1] = v1
		}
	}
	return data
}

func (s *Server) ResetAttestPool(threshold uint64) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if threshold == 0 {
		s.attestpool = make(map[uint64]map[string]*ethpb.Attestation)
	} else {
		for slot, _ := range s.attestpool {
			if slot < threshold {
				delete(s.attestpool, slot)
			}
		}
	}
}

func (s *Server) AddSignedBlock(slot uint64, pubkey string, block *ethpb.GenericSignedBeaconBlock) {
	s.validatorSetInfo.AddSignedBlock(slot, pubkey, block)
}

func (s *Server) GetAttestSet(slot uint64) *types.SlotAttestSet {
	return s.validatorSetInfo.GetAttestSet(slot)
}

func (s *Server) GetBlockSet(slot uint64) *types.SlotBlockSet {
	return s.validatorSetInfo.GetBlockSet(slot)
}

func (s *Server) GetValidatorDataSet() *types.ValidatorDataSet {
	return s.validatorSetInfo
}

func (s *Server) GetValidatorByProposeSlot(slot uint64) (int, error) {
	epochPerSlot := uint64(s.GetSlotsPerEpoch())
	epoch := slot / epochPerSlot
	duties, err := s.honestBeacon.GetProposerDuties(int(epoch))
	if err != nil {
		return 0, err
	}
	for _, duty := range duties {
		dutySlot, _ := strconv.ParseInt(duty.Slot, 10, 64)
		if uint64(dutySlot) == slot {
			idx, _ := strconv.Atoi(duty.ValidatorIndex)
			return idx, nil
		}
	}
	return 0, errors.New("not found")
}

func (s *Server) GetProposeDuties(epoch int) ([]types.ProposerDuty, error) {
	// get propose duties from an honest beacon node.
	return s.honestBeacon.GetProposerDuties(epoch)
}

func (s *Server) GetProposeDutiesFromAttack(epoch int) ([]types.ProposerDuty, error) {
	// get propose duties from local beacon node.
	return s.beaconClient.GetProposerDuties(epoch)
}

func (s *Server) SlotsPerEpoch() int {
	return s.GetSlotsPerEpoch()
}

func (s *Server) GetValidatorRole(slot int, valIdx int) types.RoleType {
	if slot < 0 {
		header, err := s.beaconClient.GetLatestBeaconHeader()
		if err != nil {
			return types.NormalRole
		}
		slot, _ = strconv.Atoi(header.Header.Message.Slot)
	}
	s.strategyMu.RLock()
	defer s.strategyMu.RUnlock()
	return s.strategy.GetValidatorRole(valIdx, int64(slot))
}

func (s *Server) GetInternalSlotStrategy() []*slotstrategy.InternalSlotStrategy {
	s.strategyMu.RLock()
	defer s.strategyMu.RUnlock()
	return append([]*slotstrategy.InternalSlotStrategy(nil), s.internal...)
}
func (s *Server) GetSlotRoot(slot int64) (string, error) {
	return s.beaconClient.GetSlotRoot(slot)
}

func (s *Server) dumpDuties(epoch int64) error {
	duties, err := s.GetProposeDutiesFromAttack(int(epoch))
	if err != nil {
		return err
	}
	for _, duty := range duties {
		log.WithFields(log.Fields{
			"epoch":     epoch,
			"slot":      duty.Slot,
			"validator": duty.ValidatorIndex,
		}).Trace("epoch duty")
	}
	return nil
}

// Clone strategy snapshots before changing their maps or validator scopes.
func cloneStrategy(input *types.Strategy) *types.Strategy {
	if input == nil {
		return &types.Strategy{}
	}
	out := *input
	out.Validators = append([]types.ValidatorStrategy(nil), input.Validators...)
	out.Slots = make([]types.SlotStrategy, len(input.Slots))
	for i, v := range input.Slots {
		out.Slots[i] = v
		out.Slots[i].Actions = map[string]string{}
		for k, a := range v.Actions {
			out.Slots[i].Actions[k] = a
		}
	}
	return &out
}

func (s *Server) UpdateStrategy(strategy types.Strategy) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	strategy = *cloneStrategy(&strategy)
	check := strategy.Uid != ""
	if check && dbmodel.GetStrategyByUUID(strategy.Uid) != nil {
		return errors.New("strategy already exists")
	}
	if err := s.installStrategy(strategy); err != nil {
		return err
	}
	dbmodel.InsertNewStrategy(&strategy)
	if check && s.config.EnableFeedback {
		s.mux.Lock()
		s.historyStrategy.Add(strategy.Uid, HistoryStrategy{Strategy: strategy})
		s.mux.Unlock()
		newParsed, err := slotstrategy.ParseToInternalSlotStrategy(s, strategy.Slots)
		if err != nil {
			return err
		}
		s.feedBacker.AddNewStrategy(strategy.Uid, strategy, newParsed)
	}
	return nil
}

// installStrategy publishes rules and validator scopes together after validation.
// Caller serializes updates and owns the incoming snapshot.
func (s *Server) installStrategy(strategy types.Strategy) error {
	next := s.GetStrategy()
	if strategy.Category == "background" {
		// Broadcast callbacks carry only a slot, so enforce the scope here.
		if s.minMaliciousIdx != s.maxMaliciousIdx || len(strategy.Validators) != 1 || strategy.Validators[0].ValidatorIndex != s.minMaliciousIdx || strategy.Uid == "" {
			return errors.New("background requires a UID and the local validator")
		}
		for _, rule := range strategy.Slots {
			slot, err := strconv.ParseInt(rule.Slot, 10, 64)
			if err != nil || slot < 0 || rule.Slot != strconv.FormatInt(slot, 10) || strategy.GetValidatorRole(s.minMaliciousIdx, slot) != types.AttackerRole {
				return errors.New("background slot outside validator scope")
			}
		}
		next = &strategy
	} else if strategy.Category == "ai-selfish" {
		var err error
		next, err = mergeSelfish(next, strategy, s.minMaliciousIdx, s.maxMaliciousIdx, common.CurrentSlot())
		if err != nil {
			return err
		}
	} else {
		if strategy.Category == "ai" {
			kept := make([]types.SlotStrategy, 0, len(next.Slots))
			for _, v := range next.Slots {
				slot, err := strconv.ParseInt(v.Slot, 10, 64)
				if err != nil || slot >= common.CurrentSlot() {
					kept = append(kept, v)
				}
			}
			next.Slots = kept
		}
		for _, v := range strategy.Slots {
			found := false
			for i, old := range next.Slots {
				if old.Slot == v.Slot {
					if old.Level <= v.Level {
						next.Slots[i] = v
					}
					found = true
					break
				}
			}
			if !found {
				next.Slots = append(next.Slots, v)
			}
		}

	}
	next.Uid = strategy.Uid
	next.Category = strategy.Category
	parsed, err := slotstrategy.ParseToInternalSlotStrategy(s, next.Slots)
	if err != nil {
		return err
	}
	oldUIDs := map[string]string{}
	for _, rule := range s.GetInternalSlotStrategy() {
		oldUIDs[rule.Slot.StrValue()] = rule.UID
	}
	for _, rule := range parsed {
		rule.UID = oldUIDs[rule.Slot.StrValue()]
		for _, updated := range strategy.Slots {
			if updated.Slot == rule.Slot.StrValue() && updated.Level == rule.Level {
				rule.UID = strategy.Uid
			}
		}
	}
	if strategy.Category == "ai-selfish" && int64(strategy.Validators[0].AttackerStartSlot) <= common.CurrentSlot() {
		return errors.New("selfish target expired during strategy preparation")
	}
	s.strategyMu.Lock()
	s.strategy = next
	s.internal = parsed
	s.strategyMu.Unlock()
	s.recordInstalled(strategy)
	return nil
}

func (s *Server) GetSlotStartTime(slot int) (int64, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	key := fmt.Sprintf("slot_start_time_%d", slot)
	if v, ok := s.cache.Get(key); ok {
		return v.(int64), true
	}
	return 0, false
}

func (s *Server) SetSlotStartTime(slot int, time int64) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	key := fmt.Sprintf("slot_start_time_%d", slot)
	if _, ok := s.cache.Get(key); !ok {
		s.cache.Add(key, time)
	}
}

func (s *Server) GetCurSlot() int64 {
	key := fmt.Sprintf("cur_slot")
	s.mux.Lock()
	defer s.mux.Unlock()
	if v, ok := s.hotdata[key]; ok {
		return v.(int64)
	}
	return 0
}

func (s *Server) SetCurSlot(slot int64) {
	key := fmt.Sprintf("cur_slot")
	s.mux.Lock()
	defer s.mux.Unlock()
	if v, ok := s.hotdata[key]; !ok {
		s.hotdata[key] = slot
	} else {
		if v.(int64) < slot {
			s.hotdata[key] = slot
		}
	}
}

func (s *Server) HandleEndStrategy() {
	if !s.config.EnableFeedback {
		log.Info("feed back disabled")
		return
	}

	ch := make(chan feedback.StrategyEndEvent, 10)
	sub := s.feedBacker.SubscribeStrategyEndEvent(ch)
	if sub == nil {
		log.Error("subscribe strategy end event failed")
		return
	}
	defer sub.Unsubscribe()
	for {
		select {
		case ev := <-ch:
			log.WithFields(log.Fields{
				"uid": ev.Uid,
			}).Debug("got strategy end event")
			uid := ev.Uid
			if v, exist := s.historyStrategy.Get(uid); exist {
				storeStrategy := dbmodel.GetStrategyByUUID(uid)
				historyInfo := v.(HistoryStrategy)
				// get reorg event count.
				totalReorgCount := 0
				totalImpactCount := 0
				normalTargetAmount := int64(290680)
				//normalHeadAmount := int64(156520)
				finalHonestLoseRate := float64(0.0)
				finalAttackerLoseRate := float64(0.0)
				for i := ev.MinEpoch; i <= ev.MaxEpoch; i++ {
					reorgCount := dbmodel.GetReorgCountByEpoch(i)
					impactCount := dbmodel.GetImpactValidatorCount(s.maxMaliciousIdx, normalTargetAmount, i)
					log.WithFields(log.Fields{
						"epoch":  i,
						"reorg":  reorgCount,
						"impact": impactCount,
					}).Debug("strategy feedback")
					honestLoseRate, attackerLoseRate := calcLoseRate(dbmodel.GetRewardListByEpoch(i), normalTargetAmount, s.maxMaliciousIdx)
					finalHonestLoseRate += honestLoseRate
					finalAttackerLoseRate += attackerLoseRate
					totalReorgCount += reorgCount
					totalImpactCount += impactCount
				}
				historyInfo.FeedBackInfo = &types.FeedBackInfo{
					HonestLoseRate:   finalHonestLoseRate,
					AttackerLoseRate: finalAttackerLoseRate,
				}
				storeStrategy.MinEpoch = ev.MinEpoch
				storeStrategy.MaxEpoch = ev.MaxEpoch
				storeStrategy.ReorgCount = totalReorgCount
				storeStrategy.ImpactValidatorCount = totalImpactCount
				storeStrategy.IsEnd = true
				storeStrategy.HonestLoseRateAvg = finalHonestLoseRate / float64(ev.MaxEpoch-ev.MinEpoch+1)
				storeStrategy.AttackerLoseRateAvg = finalAttackerLoseRate / float64(ev.MaxEpoch-ev.MinEpoch+1)
				dbmodel.StrategyUpdate(storeStrategy)
				dbmodel.AddStrategyCount(1)

				s.historyStrategy.Add(uid, historyInfo)
				log.WithFields(log.Fields{
					"uid":  uid,
					"info": historyInfo,
				}).Debug("update strategy feedback info")
			}
		}

	}
}

func (s *Server) GetFeedBack(uid string) (types.FeedBackInfo, error) {
	if !s.config.EnableFeedback {
		return types.FeedBackInfo{}, errors.New("feedback is disabled")
	}
	v, exist := s.historyStrategy.Get(uid)
	if exist {
		historyInfo := v.(HistoryStrategy)
		if historyInfo.FeedBackInfo != nil {
			return *historyInfo.FeedBackInfo, nil
		} else {
			return types.FeedBackInfo{}, errors.New("strategy feedback not generated")
		}
	}
	if st := dbmodel.GetStrategyByUUID(uid); st != nil && st.IsEnd {
		return types.FeedBackInfo{
			st.HonestLoseRateAvg,
			st.AttackerLoseRateAvg,
		}, nil

	} else {
		return types.FeedBackInfo{}, errors.New("strategy not found or not finished")
	}

}

func (s *Server) CommitValidatorsKeys(pubkeys []string, privates []string) error {
	if len(pubkeys) != len(privates) {
		return errors.New("pubkeys and privates length not match")
	}
	s.mux.Lock()
	defer s.mux.Unlock()
	if s.validatorsKeysCache == nil {
		s.validatorsKeysCache = make(map[string]validatorKeysInfo)
	}
	for i, pubkey := range pubkeys {
		if _, exist := s.validatorsKeysCache[pubkey]; exist {
			continue
		}
		s.validatorsKeysCache[pubkey] = validatorKeysInfo{
			index:   i,
			private: privates[i],
		}
	}
	return nil

}

func (s *Server) GetValidatorsKeys(idx int) (string, string, error) {
	s.mux.Lock()
	defer s.mux.Unlock()
	for pubkey, v := range s.validatorsKeysCache {
		if v.index == idx {
			return pubkey, v.private, nil
		}
	}
	return "", "", fmt.Errorf("validator keys not found for index %d", idx)
}

func (s *Server) GetValidatorKey(pubkey string) (string, error) {
	s.mux.Lock()
	defer s.mux.Unlock()
	if v, exist := s.validatorsKeysCache[pubkey]; exist {
		return v.private, nil
	}
	return "", fmt.Errorf("validator key not found for pubkey %s", pubkey)
}

func (s *Server) GetBeaconState(slot string) (*spec.VersionedBeaconState, error) {
	state, err := s.beaconClient.GetBeaconState(slot)
	if err != nil {
		return nil, fmt.Errorf("get state by root failed: %w", err)
	}
	return state, nil
}

func (s *Server) FetchHonestBlocksAttestations(slots []int64) ([]*ethpb.Attestation, error) {
	atts, err := s.honestBeacon.FetchBlocksAttestations(slots)
	if err != nil {
		return nil, err
	}
	// parse atts to *ethpb.Attestation.
	results := make([]*ethpb.Attestation, 0, len(atts))
	for _, att := range atts {
		r := &ethpb.Attestation{
			Data: &ethpb.AttestationData{
				Slot: primitives.Slot(att.Data.Slot),
				Source: &ethpb.Checkpoint{
					Root:  att.Data.Source.Root[:],
					Epoch: primitives.Epoch(att.Data.Source.Epoch),
				},
				Target: &ethpb.Checkpoint{
					Root:  att.Data.Target.Root[:],
					Epoch: primitives.Epoch(att.Data.Target.Epoch),
				},
				BeaconBlockRoot: att.Data.BeaconBlockRoot[:],
				CommitteeIndex:  primitives.CommitteeIndex(att.Data.Index),
			},
			AggregationBits: att.AggregationBits,
			Signature:       att.Signature[:],
		}
		results = append(results, r)
	}
	return results, nil
}

func (s *Server) GetLibraryParam() types.LibraryParams {
	return types.LibraryParams{
		Attacker:          utils.WrapToAttacker(s),
		MaxValidatorIndex: s.maxMaliciousIdx,
		MinValidatorIndex: s.minMaliciousIdx,
		Extend:            make(map[string]interface{}),
	}
}

// calcLoseRate return honestLoseRate and attackerLoseRate.
func calcLoseRate(rewards []*dbmodel.AttestReward, normalTargetAmount int64, maxMaliciousIdx int) (float64, float64) {
	honestLoseRate := float64(0.0)
	honestCount := 0
	attackerLoseRate := float64(0.0)
	attackerCount := 0
	// calc every validator loseRate and get average.
	// loseRate := (normalTargetAmount - reward.TargetAmount)/normalTargetAmount
	// and if rewards.ValidatorIndex <= maxMaliciousIdx, it is attacker.
	for _, reward := range rewards {
		loseRate := float64(normalTargetAmount-reward.TargetAmount) / float64(normalTargetAmount)
		if reward.ValidatorIndex <= maxMaliciousIdx {
			attackerLoseRate += loseRate
			attackerCount++
		} else {
			honestLoseRate += loseRate
			honestCount++
		}
	}
	if honestCount > 0 {
		honestLoseRate = honestLoseRate / float64(honestCount)
	}
	if attackerCount > 0 {
		attackerLoseRate = attackerLoseRate / float64(attackerCount)
	}
	return honestLoseRate, attackerLoseRate
}
