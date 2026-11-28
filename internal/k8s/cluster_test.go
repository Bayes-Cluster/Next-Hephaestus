package k8s

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHAMiAllocationAndUtilization(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/scheduler":
			_, _ = io.WriteString(w, `GPUDeviceMemoryLimit{nodeid="node",deviceuuid="gpu",devicetype="test"} 8000
GPUDeviceCoreAllocated{nodeid="node",deviceuuid="gpu"} 25
GPUDeviceMemoryAllocated{nodeid="node",deviceuuid="gpu"} 2000
GPUDeviceSharedNum{nodeid="node",deviceuuid="gpu"} 2
`)
		case "/device":
			_, _ = io.WriteString(w, `hami_host_gpu_memory_used_bytes{node="node",device_uuid="gpu"} 500
hami_host_gpu_utilization_ratio{node="node",device_uuid="gpu"} 12
`)
		}
	}))
	defer endpoint.Close()
	out := readHAMi(t.Context(), endpoint.URL+"/scheduler", endpoint.URL+"/device")
	if !out.Enabled || len(out.GPUs) != 1 {
		t.Fatal(out)
	}
	want := ClusterGPU{Node: "node", DeviceUUID: "gpu", Model: "test", MemoryTotal: 8000, MemoryAllocated: 2000, MemoryUsed: 500, CoreAllocated: .25, CoreUtilization: .12, SharedContainers: 2}
	if out.GPUs[0] != want {
		t.Fatalf("GPU = %+v", out.GPUs[0])
	}
}
