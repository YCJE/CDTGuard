package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"sort"
	"time"

	"cdtguard/internal/domain"
)

func PublicPoolID(poolID int64) string {
	sum := sha256.Sum256([]byte("cdtguard:pool:" + itoa(poolID)))
	return "p" + hex.EncodeToString(sum[:])[:16]
}

func itoa(v int64) string {
	// Local tiny helper avoids pulling formatting into hot paths.
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func staleDuration(intervalSec int) time.Duration {
	if intervalSec < 60 {
		intervalSec = 300
	}
	d := time.Duration(intervalSec) * time.Second * 3
	if d < 15*time.Minute {
		d = 15 * time.Minute
	}
	return d
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// BuildOverview derives the full admin read model from the latest persisted state.
func (s *Store) BuildOverview(ctx context.Context, now time.Time) (domain.Overview, error) {
	settings, err := s.GetSettings(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	pools, err := s.ListPools(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	poolRuntimes, err := s.ListPoolRuntimes(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	instances, err := s.ListInstances(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	instRuntimes, err := s.ListInstanceRuntimes(ctx)
	if err != nil {
		return domain.Overview{}, err
	}
	month := now.In(domain.BillingZone).Format("2006-01")
	latches, err := s.ListLatchesForMonth(ctx, month)
	if err != nil {
		return domain.Overview{}, err
	}
	accountNames := make(map[int64]string, len(accounts))
	accountSites := make(map[int64]string, len(accounts))
	for _, a := range accounts {
		accountNames[a.ID] = a.Name
		accountSites[a.ID] = a.SiteType
	}

	staleAfter := staleDuration(settings.GuardIntervalSec)
	instCount := map[int64]int{}
	runCount := map[int64]int{}
	for _, inst := range instances {
		instCount[inst.PoolID]++
		rt, ok := instRuntimes[inst.ID]
		if ok && rt.Status == domain.StatusRunning {
			runCount[inst.PoolID]++
		}
	}

	latest := time.Time{}
	touch := func(t *time.Time) {
		if t != nil && t.After(latest) {
			latest = *t
		}
	}
	poolViews := make([]domain.PoolView, 0, len(pools))
	poolByID := make(map[int64]domain.PoolView, len(pools))
	for _, p := range pools {
		touch(&p.UpdatedAt)
		rt := poolRuntimes[p.ID]
		pv := domain.PoolView{
			ID:               p.ID,
			AccountID:        p.AccountID,
			AccountName:      accountNames[p.AccountID],
			SiteType:         accountSites[p.AccountID],
			Scope:            p.Scope,
			Name:             p.Name,
			QuotaGB:          p.QuotaGB,
			WarningGB:        p.WarningGB,
			StopGB:           p.StopGB,
			GuardMode:        p.GuardMode,
			GuardPaused:      p.GuardPaused,
			AutoRecover:      p.AutoRecover,
			UsedGB:           rt.UsedGB,
			BillingMonth:     rt.BillingMonth,
			FetchedAt:        rt.FetchedAt,
			SampledAt:        rt.SampledAt,
			LastError:        rt.LastError,
			LastErrorAt:      rt.LastErrorAt,
			ByRegion:         rt.ByRegion,
			InstanceCount:    instCount[p.ID],
			RunningCount:     runCount[p.ID],
			CreatedAt:        p.CreatedAt,
			UpdatedAt:        p.UpdatedAt,
		}
		if p.QuotaGB > 0 {
			pv.Percentage = round2(rt.UsedGB / p.QuotaGB * 100)
		}
		pv.RemainingGB = math.Max(0, p.QuotaGB-rt.UsedGB)
		if pv.RemainingGB < 0.0005 {
			pv.RemainingGB = 0
		}
		stale := rt.FetchedAt == nil || rt.IsStale || now.Sub(*rt.FetchedAt) > staleAfter || (rt.BillingMonth != "" && rt.BillingMonth != month)
		if rt.BillingMonth == "" {
			stale = true
		}
		pv.IsStale = stale
		touch(rt.FetchedAt)
		touch(rt.LastErrorAt)
		if l, ok := latches[p.ID]; ok {
			touch(&l.TriggeredAt)
			if l.ResolvedAt != nil {
				touch(l.ResolvedAt)
			}
			lv := &domain.GuardLatchView{ID: l.ID, BillingMonth: l.BillingMonth, State: l.State, TriggeredAt: l.TriggeredAt, TriggerUsedGB: l.TriggerUsedGB, ResolvedAt: l.ResolvedAt, ResolvedBy: l.ResolvedBy}
			if l.State == domain.LatchActive || l.State == domain.LatchOverridden {
				pv.ActiveLatch = lv
			}
		}
		switch {
		// An active latch is an explicit hard block that still rejects manual
		// starts. Surface it even when protection is paused or switched off so
		// the UI always offers the reset/rearm entry point.
		case pv.ActiveLatch != nil && pv.ActiveLatch.State == domain.LatchActive:
			pv.ProtectionStatus = domain.ProtectionLatched
		case p.GuardMode == domain.GuardModeOff:
			pv.ProtectionStatus = domain.ProtectionDisabled
		case p.GuardPaused:
			pv.ProtectionStatus = domain.ProtectionPaused
		case pv.ActiveLatch != nil && pv.ActiveLatch.State == domain.LatchOverridden:
			pv.ProtectionStatus = domain.ProtectionOverridden
		case stale:
			pv.ProtectionStatus = domain.ProtectionStale
		case p.StopGB > 0 && rt.UsedGB >= p.StopGB:
			// Over the stop line but guard is in notify-only mode.
			pv.ProtectionStatus = domain.ProtectionWarning
		case p.WarningGB > 0 && rt.UsedGB >= p.WarningGB:
			pv.ProtectionStatus = domain.ProtectionWarning
		default:
			pv.ProtectionStatus = domain.ProtectionNormal
		}
		poolViews = append(poolViews, pv)
		poolByID[p.ID] = pv
	}
	sort.Slice(poolViews, func(i, j int) bool { return poolViews[i].ID < poolViews[j].ID })

	instViews := make([]domain.InstanceView, 0, len(instances))
	for _, inst := range instances {
		touch(&inst.UpdatedAt)
		pv := poolByID[inst.PoolID]
		rt, ok := instRuntimes[inst.ID]
		if !ok {
			rt = domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusUnknown}
		}
		touch(rt.StatusUpdatedAt)
		touch(rt.IPUpdatedAt)
		instViews = append(instViews, domain.InstanceView{
			ID:                   inst.ID,
			PoolID:               inst.PoolID,
			PoolName:             pv.Name,
			AccountID:            pv.AccountID,
			AccountName:          pv.AccountName,
			SiteType:             pv.SiteType,
			Scope:                pv.Scope,
			RegionID:             inst.RegionID,
			InstanceID:           inst.InstanceID,
			Name:                 inst.Name,
			PublicAlias:          inst.PublicAlias,
			PublicID:             inst.PublicID,
			DisplayOrder:         inst.DisplayOrder,
			StopMode:             inst.StopMode,
			GuardAutoStop:        inst.GuardAutoStop,
			KeepAliveEnabled:     inst.KeepAliveEnabled,
			ScheduleEnabled:      inst.ScheduleEnabled,
			ScheduleMode:         inst.ScheduleMode,
			StartTime:            inst.StartTime,
			StopTime:             inst.StopTime,
			StartCron:            inst.StartCron,
			StopCron:             inst.StopCron,
			ManualHold:           inst.ManualHold,
			ManualHoldAt:         inst.ManualHoldAt,
			GuardStoppedMonth:    inst.GuardStoppedMonth,
			Status:               rt.Status,
			StatusUpdatedAt:      rt.StatusUpdatedAt,
			HasPublicIP:          rt.PublicIP != "",
			HasPublicIPv6:        rt.PublicIPv6 != "",
			InstanceType:         rt.InstanceType,
			ChargeType:           rt.ChargeType,
			InternetChargeType:   rt.InternetChargeType,
			NetworkType:          rt.NetworkType,
			CDTEligible:          rt.CDTEligible,
			EligibilityReason:    rt.EligibilityReason,
			LastError:            rt.LastError,
			KeepAliveFailures:    rt.KeepAliveFailures,
			KeepAliveNextAt:      rt.KeepAliveNextAt,
			PoolUsedGB:           pv.UsedGB,
			PoolQuotaGB:          pv.QuotaGB,
			PoolPercentage:       pv.Percentage,
			PoolBillingMonth:     pv.BillingMonth,
			PoolFetchedAt:        pv.FetchedAt,
			PoolStale:            pv.IsStale,
			PoolProtectionStatus: pv.ProtectionStatus,
			CreatedAt:            inst.CreatedAt,
			UpdatedAt:            inst.UpdatedAt,
		})
	}
	sort.SliceStable(instViews, func(i, j int) bool {
		if instViews[i].PoolID != instViews[j].PoolID {
			return instViews[i].PoolID < instViews[j].PoolID
		}
		if instViews[i].DisplayOrder != instViews[j].DisplayOrder {
			return instViews[i].DisplayOrder < instViews[j].DisplayOrder
		}
		return instViews[i].ID < instViews[j].ID
	})

	summary := domain.OverviewSummary{Pools: len(poolViews), Instances: len(instViews)}
	for _, pv := range poolViews {
		summary.UsedGB += pv.UsedGB
		summary.QuotaGB += pv.QuotaGB
		switch pv.ProtectionStatus {
		case domain.ProtectionWarning:
			summary.Warning++
		case domain.ProtectionLatched, domain.ProtectionOverridden:
			summary.Latched++
		case domain.ProtectionPaused:
			summary.Paused++
		case domain.ProtectionStale:
			summary.Stale++
		}
	}
	for _, iv := range instViews {
		switch iv.Status {
		case domain.StatusRunning:
			summary.Running++
		case domain.StatusStopped:
			summary.Stopped++
		}
	}
	summary.UsedGB = round2(summary.UsedGB)
	summary.QuotaGB = round2(summary.QuotaGB)
	if summary.QuotaGB > 0 {
		summary.Percentage = round2(summary.UsedGB / summary.QuotaGB * 100)
	}
	if latest.IsZero() {
		latest = time.Unix(0, 0).UTC()
	}
	return domain.Overview{
		// GeneratedAt is the newest persisted state timestamp, not the request time.
		// This keeps ETags stable between state changes so conditional polling yields 304s.
		GeneratedAt: latest.UTC(),
		PanelMode:   settings.PanelMode,
		Pools:       poolViews,
		Instances:   instViews,
		Summary:     summary,
	}, nil
}

// BuildPublicOverview builds the allowlisted guest projection. It never serializes
// admin DTOs or strips fields in the handler.
func (s *Store) BuildPublicOverview(ctx context.Context, now time.Time) (domain.PublicOverview, error) {
	settings, err := s.GetSettings(ctx)
	if err != nil {
		return domain.PublicOverview{}, err
	}
	out := domain.PublicOverview{Enabled: settings.PublicEnabled, Pools: []domain.PublicPool{}}
	if !settings.PublicEnabled {
		return out, nil
	}
	overview, err := s.BuildOverview(ctx, now)
	if err != nil {
		return out, err
	}
	for _, pool := range overview.Pools {
		if pool.InstanceCount == 0 {
			continue
		}
		pp := domain.PublicPool{
			ID:         PublicPoolID(pool.ID),
			UsedGB:     pool.UsedGB,
			QuotaGB:    pool.QuotaGB,
			Percentage: pool.Percentage,
			UpdatedAt:  pool.FetchedAt,
			Instances:  []domain.PublicInstance{},
		}
		for _, inst := range overview.Instances {
			if inst.PoolID != pool.ID {
				continue
			}
			pp.Instances = append(pp.Instances, domain.PublicInstance{ID: inst.PublicID, Name: inst.PublicAlias, Status: inst.Status})
		}
		out.Pools = append(out.Pools, pp)
		if pool.FetchedAt != nil && (out.UpdatedAt == nil || pool.FetchedAt.After(*out.UpdatedAt)) {
			t := *pool.FetchedAt
			out.UpdatedAt = &t
		}
	}
	return out, nil
}

// ResolvePublicPoolID maps an opaque public pool id back to the internal pool id.
func (s *Store) ResolvePublicPoolID(ctx context.Context, publicID string) (int64, error) {
	pools, err := s.ListPools(ctx)
	if err != nil {
		return 0, err
	}
	for _, p := range pools {
		if PublicPoolID(p.ID) == publicID {
			return p.ID, nil
		}
	}
	return 0, ErrNotFound
}

func (s *Store) GetInstanceNetwork(ctx context.Context, instanceID int64) (domain.InstanceNetwork, error) {
	inst, err := s.GetInstance(ctx, instanceID)
	if err != nil {
		return domain.InstanceNetwork{}, err
	}
	rt, _, err := s.GetInstanceRuntime(ctx, instanceID)
	if err != nil {
		return domain.InstanceNetwork{}, err
	}
	return domain.InstanceNetwork{
		InstanceID:      inst.ID,
		Name:            inst.Name,
		RegionID:        inst.RegionID,
		CloudInstanceID: inst.InstanceID,
		PublicIP:        rt.PublicIP,
		PublicIPv6:      rt.PublicIPv6,
		UpdatedAt:       rt.IPUpdatedAt,
	}, nil
}

// BuildBillingView joins cached BSS results with active accounts and instances.
func (s *Store) BuildBillingView(ctx context.Context, now time.Time) (domain.BillingView, error) {
	// GeneratedAt tracks persisted data timestamps rather than request time so
	// conditional GETs can return 304 when cached billing content is unchanged.
	latest := time.Time{}
	touch := func(t *time.Time) {
		if t != nil && t.After(latest) {
			latest = *t
		}
	}
	out := domain.BillingView{Accounts: []domain.AccountBillingView{}}
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return out, err
	}
	pools, err := s.ListPools(ctx)
	if err != nil {
		return out, err
	}
	instances, err := s.ListInstances(ctx)
	if err != nil {
		return out, err
	}
	poolAccount := map[int64]int64{}
	for _, p := range pools {
		poolAccount[p.ID] = p.AccountID
	}
	accountInstances := map[int64][]domain.Instance{}
	for _, inst := range instances {
		accountInstances[poolAccount[inst.PoolID]] = append(accountInstances[poolAccount[inst.PoolID]], inst)
	}
	cycle := now.In(domain.BillingZone).Format("2006-01")

	for _, acc := range accounts {
		view := domain.AccountBillingView{
			AccountID:     acc.ID,
			AccountName:   acc.Name,
			SiteType:      acc.SiteType,
			BillingCycle:  cycle,
			InstanceBills: []domain.InstanceBillView{},
		}
		if acc.SiteType == domain.SiteInternational {
			view.Currency = "USD"
		} else {
			view.Currency = "CNY"
		}
		if raw, fetched, lastErr, exists, err := s.GetBillingCache(ctx, acc.ID, "balance", ""); err == nil && exists {
			view.BalanceFetchedAt = fetched
			view.BalanceError = lastErr
			if len(raw) > 0 {
				var payload struct {
					Amount   float64 `json:"amount"`
					Currency string  `json:"currency"`
				}
				if json.Unmarshal(raw, &payload) == nil {
					view.Balance = &payload.Amount
					if payload.Currency != "" {
						view.Currency = payload.Currency
					}
				}
			}
		}
		if raw, fetched, lastErr, exists, err := s.GetBillingCache(ctx, acc.ID, "cdt_bill", cycle); err == nil && exists {
			view.CDTBillFetchedAt = fetched
			view.CDTBillError = lastErr
			if len(raw) > 0 {
				var payload struct {
					Total    float64 `json:"total"`
					Currency string  `json:"currency"`
				}
				if json.Unmarshal(raw, &payload) == nil {
					v := payload.Total
					view.CDTBill = &v
					if payload.Currency != "" {
						view.Currency = payload.Currency
					}
				}
			}
		}
		var costs map[string]float64
		if raw, fetched, lastErr, exists, err := s.GetBillingCache(ctx, acc.ID, "instance_bill", cycle); err == nil && exists {
			view.InstanceBillFetchedAt = fetched
			view.InstanceBillError = lastErr
			if len(raw) > 0 {
				var payload struct {
					Costs    map[string]float64 `json:"costs"`
					Currency string             `json:"currency"`
				}
				if json.Unmarshal(raw, &payload) == nil {
					costs = payload.Costs
					if payload.Currency != "" {
						view.Currency = payload.Currency
					}
				}
			}
		}
		total := 0.0
		haveCost := false
		for _, inst := range accountInstances[acc.ID] {
			item := domain.InstanceBillView{InstanceID: inst.ID, CloudInstanceID: inst.InstanceID, Name: inst.Name, RegionID: inst.RegionID}
			if costs != nil {
				if amount, ok := costs[inst.InstanceID]; ok {
					v := amount
					item.Amount = &v
					total += amount
					haveCost = true
				}
			}
			view.InstanceBills = append(view.InstanceBills, item)
		}
		if haveCost {
			rounded := round2(total)
			view.TotalInstanceCost = &rounded
		}
		touch(view.BalanceFetchedAt)
		touch(view.CDTBillFetchedAt)
		touch(view.InstanceBillFetchedAt)
		out.Accounts = append(out.Accounts, view)
	}
	if latest.IsZero() {
		latest = time.Unix(0, 0).UTC()
	}
	out.GeneratedAt = latest.UTC()
	return out, nil
}
