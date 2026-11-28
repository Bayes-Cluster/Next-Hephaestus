package billing

import "testing"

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
