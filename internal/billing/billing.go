package billing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type Sample struct {
	Namespace   string
	GroupID     string
	Bucket      api.UsageBucket
	RateVersion string
}

type debtor struct {
	tenant, group string
}

type Source interface {
	BillingSamples(context.Context) ([]Sample, error)
	ReconcileDevPodBilling(context.Context, *store.Store, []string) error
}

type Engine struct {
	Store  *store.Store
	Source Source
	Config *config.Config
}

func FractionalGPU(gpu, memory, cores, cardMemory int64) (float64, error) {
	if memory == 0 && cores == 0 {
		return float64(gpu), nil
	}
	if memory > 0 && cardMemory <= 0 {
		return 0, errors.New("HAMi memory requests require configured card memory")
	}
	var mem float64
	if memory > 0 {
		mem = float64(memory) / float64(cardMemory)
	}
	return float64(gpu) * math.Max(mem, float64(cores)/100), nil
}

func Price(b api.UsageBucket, flavor *int64, r api.UnitRates) (int64, error) {
	if math.IsNaN(b.VGPUFraction) || math.IsInf(b.VGPUFraction, 0) {
		return 0, errors.New("vgpu_fraction must be finite")
	}
	if math.IsNaN(b.StorageGiB) || math.IsInf(b.StorageGiB, 0) {
		return 0, errors.New("storage_gib must be finite")
	}
	cost := new(big.Rat)
	if flavor != nil {
		cost.SetFrac64(*flavor, 60)
	} else {
		add := func(quantity *big.Rat, rate, units int64) {
			cost.Add(cost, new(big.Rat).Mul(quantity, new(big.Rat).SetFrac64(rate, units)))
		}
		add(new(big.Rat).SetInt64(b.CPUMillis), r.CPUCoreHourMicros, 60000)
		add(new(big.Rat).SetInt64(b.MemoryMiB), r.MemoryGiBHourMicros, 61440)
		add(new(big.Rat).SetFloat64(b.VGPUFraction), r.GPUHourMicros, 60)
		add(new(big.Rat).SetFloat64(b.StorageGiB), r.StorageGiBDayMicros, 1440)
	}
	cost.Add(cost, big.NewRat(1, 2))
	value := new(big.Int).Quo(cost.Num(), cost.Denom())
	if !value.IsInt64() || value.Sign() < 0 {
		return 0, errors.New("usage cost out of range")
	}
	return value.Int64(), nil
}

func (e Engine) Tick(ctx context.Context, now time.Time) error {
	samples, sampleErr := e.Source.BillingSamples(ctx)
	tenants, err := e.Store.Tenants(ctx)
	if err != nil {
		return errors.Join(sampleErr, err)
	}
	byNamespace := make(map[string]string, len(tenants))
	for _, t := range tenants {
		byNamespace[t.Namespace] = t.ID
	}
	cfg := e.Config.Billing
	prepaid := cfg.Mode == "prepaid"
	type rateResult struct {
		card api.RateCardVersion
		err  error
	}
	rates := map[int64]rateResult{}
	// Each batch meters one tenant's usage under one of its groups.
	batches := make(map[debtor][]api.UsageBucket)
	err = sampleErr
	for _, sample := range samples {
		id := byNamespace[sample.Namespace]
		if id == "" {
			continue
		}
		b := sample.Bucket
		b.BucketStart = now.UTC().Truncate(time.Minute)
		var version int64
		if sample.RateVersion != "" {
			var parseErr error
			version, parseErr = strconv.ParseInt(sample.RateVersion, 10, 64)
			if parseErr != nil || version < 1 {
				err = errors.Join(err, fmt.Errorf("pod %s has invalid rate version %q", b.WorkloadUID, sample.RateVersion))
				continue
			}
		}
		rate, cached := rates[version]
		if !cached {
			rate.card, rate.err = e.Store.RateVersion(ctx, version)
			if version == 0 && errors.Is(rate.err, sql.ErrNoRows) {
				rate.err = nil
				rate.card.UnitRates = cfg.RateCard
				rate.card.FlavorRates = make(map[string]*int64, len(e.Config.Flavors))
				for _, f := range e.Config.Flavors {
					rate.card.FlavorRates[f.Name] = f.HourlyRateMicros
				}
			}
			rates[version] = rate
		}
		if rate.err != nil {
			err = errors.Join(err, fmt.Errorf("pod %s rate version %d: %w", b.WorkloadUID, version, rate.err))
			continue
		}
		amount, priceErr := Price(b, rate.card.FlavorRates[b.Flavor], rate.card.UnitRates)
		if priceErr != nil {
			err = errors.Join(err, priceErr)
			continue
		}
		b.CostMicros = amount
		who := debtor{id, sample.GroupID}
		batches[who] = append(batches[who], b)
	}
	const batchSize = 100
	for who, buckets := range batches {
		for start := 0; start < len(buckets); start += batchSize {
			batch := buckets[start:min(start+batchSize, len(buckets))]
			batchErr := e.Store.MeterBatch(ctx, who.tenant, who.group, batch, prepaid)
			if batchErr == nil {
				continue
			}
			err = errors.Join(err, batchErr)
			if len(batch) > 1 && ctx.Err() == nil {
				for _, b := range batch {
					err = errors.Join(err, e.Store.Meter(ctx, who.tenant, who.group, b, prepaid))
				}
			}
		}
	}
	if prepaid {
		groups, arrearsErr := e.Store.AdvanceArrears(ctx, now, time.Duration(cfg.GracePeriodMinutes)*time.Minute)
		err = errors.Join(err, arrearsErr)
		if arrearsErr == nil {
			err = errors.Join(err, e.Source.ReconcileDevPodBilling(ctx, e.Store, groups))
		}
	}
	return err
}

func (e Engine) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
			err := e.Tick(tickCtx, now)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Error("billing tick failed", "error", err)
			}
		}
	}
}
