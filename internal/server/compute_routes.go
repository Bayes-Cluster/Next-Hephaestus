package server

func (s server) registerComputeRoutes(mux *routes) {
	mux.HandleFunc("POST /api/v1/devpods", s.protected(s.createDevPod))
	mux.HandleFunc("GET /api/v1/devpods", s.protected(s.listDevPods))
	mux.HandleFunc("GET /api/v1/devpods/{name}", s.protected(s.getDevPod))
	mux.HandleFunc("GET /api/v1/devpods/{name}/logs", s.protected(s.devPodLogs))
	mux.HandleFunc("DELETE /api/v1/devpods/{name}", s.protected(s.deleteDevPod))
	mux.HandleFunc("GET /api/v1/devpods/{name}/exec", s.protected(s.execDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/exec", s.protected(s.runDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/stop", s.protected(s.stopDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/start", s.protected(s.startDevPod))
	mux.HandleFunc("POST /api/v1/devpods/{name}/sync", s.protected(s.syncDevPod))
	mux.HandleFunc("PATCH /api/v1/devpods/{name}", s.protected(s.updateDevPod))
	mux.HandleFunc("/api/v1/devpods/{name}/proxy/{port}", s.protected(s.proxyDevPod))
	mux.HandleFunc("/api/v1/devpods/{name}/proxy/{port}/{rest...}", s.protected(s.proxyDevPod))
	mux.HandleFunc("POST /api/v1/workflows", s.protected(s.submitWorkflow))
	mux.HandleFunc("GET /api/v1/workflows", s.protected(s.listWorkflows))
	mux.HandleFunc("GET /api/v1/workflows/{name}", s.protected(s.getWorkflow))
	mux.HandleFunc("GET /api/v1/workflows/{name}/logs", s.protected(s.workflowLogs))
	mux.HandleFunc("POST /api/v1/workflows/{name}/terminate", s.protected(s.terminateWorkflow))
	mux.HandleFunc("DELETE /api/v1/workflows/{name}", s.protected(s.deleteWorkflow))
	mux.HandleFunc("GET /api/v1/usage", s.protected(s.usage))
}
