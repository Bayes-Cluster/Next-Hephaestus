package billing

import (
	"math"
	"strings"
	"testing"

	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

func TestPriceRejectsNonFiniteUsage(t *testing.T) {
	flat := int64(60)
	for _, rate := range []*int64{nil, &flat} {
		for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			for field, bucket := range map[string]api.UsageBucket{
				"vgpu_fraction": {VGPUFraction: value},
				"storage_gib":   {StorageGiB: value},
			} {
				if _, err := Price(bucket, rate, api.UnitRates{}); err == nil || !strings.Contains(err.Error(), field) {
					t.Fatalf("%s=%v: expected field-specific error, got %v", field, value, err)
				}
			}
		}
	}
	for _, rate := range []*int64{nil, &flat} {
		if got, err := Price(api.UsageBucket{StorageGiB: 1.25}, rate, api.UnitRates{StorageGiBDayMicros: 1440}); got != 1 || err != nil {
			t.Fatalf("finite price = %d, %v", got, err)
		}
	}
}

func TestFractionalGPU(t *testing.T) {
	for _, tc := range []struct {
		gpu, mem, cores, card int64
		want                  float64
	}{
		{1, 0, 0, 0, 1}, {1, 4096, 25, 8192, .5}, {2, 2048, 75, 8192, 1.5}, {1, 0, 25, 0, .25},
	} {
		got, err := FractionalGPU(tc.gpu, tc.mem, tc.cores, tc.card)
		if err != nil || got != tc.want {
			t.Errorf("%+v: %v %v", tc, got, err)
		}
	}
}
