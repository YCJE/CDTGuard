package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"cdtguard/internal/domain"
)

// seedLargeOverview creates 20 pools and 200 instances to exercise the read model
// at the scale stated in the performance budget.
func seedLargeOverview(b *testing.B) *Store {
	b.Helper()
	st, err := Open(b.TempDir())
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	cfg := domain.DefaultSettings()
	cfg.PanelMode = domain.PanelMulti
	if err = st.Initialize(ctx, "benchmark-password", cfg); err != nil {
		b.Fatalf("init: %v", err)
	}
	now := time.Now()
	month := now.In(domain.BillingZone).Format("2006-01")
	for a := 0; a < 10; a++ {
		acc, err := st.CreateAccount(ctx, domain.SiteChina, fmt.Sprintf("account-%d", a), fmt.Sprintf("AK-%d", a), "SECRET")
		if err != nil {
			b.Fatalf("account: %v", err)
		}
		for _, scope := range []string{domain.ScopeChina, domain.ScopeInternational} {
			quota := 20.0
			if scope == domain.ScopeInternational {
				quota = 200
			}
			pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: scope, Name: fmt.Sprintf("pool-%d-%s", a, scope), QuotaGB: quota, WarningGB: quota * 0.8, StopGB: quota * 0.9, GuardMode: domain.GuardModeStop})
			if err != nil {
				b.Fatalf("pool: %v", err)
			}
			_ = st.SavePoolSample(ctx, pool.ID, month, quota*0.35, 35, now, map[string]float64{"cn-hangzhou": quota * 0.35}, "auto")
			for i := 0; i < 10; i++ {
				inst, err := st.CreateInstance(ctx, domain.Instance{PoolID: pool.ID, RegionID: "cn-hangzhou", InstanceID: fmt.Sprintf("i-%d-%s-%d", a, scope, i), Name: fmt.Sprintf("node-%d", i), StopMode: domain.StopModeStopCharging, GuardAutoStop: true})
				if err != nil {
					b.Fatalf("instance: %v", err)
				}
				_ = st.SaveInstanceRuntime(ctx, domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusRunning, PublicIP: fmt.Sprintf("203.0.113.%d", i+1), StatusUpdatedAt: &now, CDTEligible: true})
			}
		}
	}
	return st
}

func BenchmarkBuildOverview200Instances(b *testing.B) {
	st := seedLargeOverview(b)
	ctx := context.Background()
	now := time.Now()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		overview, err := st.BuildOverview(ctx, now)
		if err != nil {
			b.Fatalf("overview: %v", err)
		}
		if overview.Summary.Instances != 200 || len(overview.Pools) != 20 {
			b.Fatalf("unexpected scale: %#v", overview.Summary)
		}
		raw, err := json.Marshal(overview)
		if err != nil {
			b.Fatalf("marshal: %v", err)
		}
		if len(raw) == 0 {
			b.Fatal("empty payload")
		}
	}
}
