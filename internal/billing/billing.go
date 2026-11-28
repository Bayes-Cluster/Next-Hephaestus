package billing

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"math/big"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type Sample struct {
	Namespace string
	Bucket    api.UsageBucket
}

type Source interface {
	BillingSamples(context.Context) ([]Sample, error)
	SuspendDevPods(context.Context, string) error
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
	rates := make(map[string]*int64, len(e.Config.Flavors))
	for _, f := range e.Config.Flavors {
		rates[f.Name] = f.HourlyRateMicros
	}
	err = sampleErr
	for _, sample := range samples {
		id := byNamespace[sample.Namespace]
		if id == "" {
			continue
		}
		b := sample.Bucket
		b.BucketStart = now.UTC().Truncate(time.Minute)
		amount, priceErr := Price(b, rates[b.Flavor], cfg.RateCard)
		if priceErr != nil {
			err = errors.Join(err, priceErr)
			continue
		}
		b.CostMicros = amount
		err = errors.Join(err, e.Store.Meter(ctx, id, b, prepaid))
	}
	if prepaid {
		namespaces, arrearsErr := e.Store.AdvanceArrears(ctx, now, time.Duration(cfg.GracePeriodMinutes)*time.Minute)
		err = errors.Join(err, arrearsErr)
		for _, ns := range namespaces {
			err = errors.Join(err, e.Source.SuspendDevPods(ctx, ns))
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
