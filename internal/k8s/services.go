package k8s

import (
	"sync"
	"sync/atomic"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/storage"
	"github.com/Bayes-Cluster/Next-Hephaestus/internal/store"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

type dependencies struct {
	client         kubernetes.Interface
	dynamic        dynamic.Interface
	cfg            *config.Config
	dataStore      *store.Store
	historyStore   *store.Store
	enqueueHistory func(api.JobRecord)
	storageLocksMu sync.Mutex
	storageLocks   map[string]*tenantStorageLock
	workloadCache  *workloadCache
}

type Services struct {
	Jobs            *Jobs
	DevPods         *DevPods
	WorkflowService *WorkflowService
	Storage         *Storage
	Transfers       *Transfers
	Observer        *Observer
}

type Jobs struct {
	*dependencies
	storage   *Storage
	transfers *Transfers
}

type DevPods struct {
	*dependencies
	jobs      *Jobs
	storage   *Storage
	transfers *Transfers
	observer  *Observer
	reaperMu  sync.Mutex
}

type WorkflowService struct {
	*dependencies
	jobs      *Jobs
	storage   *Storage
	transfers *Transfers
	// sweepNoResource records when the submission sweep last found no Workflow resource on
	// the cluster (unix seconds, 0 = unknown), so it looks again no more often than its retry
	// interval without erroring.
	sweepNoResource atomic.Int64
}

type Storage struct {
	*dependencies
	transfers *Transfers
	jobs      *Jobs
}

type Transfers struct {
	*dependencies
	storage       *Storage
	objectStorage *storage.S3
	syncImage     string
}

type Observer struct {
	*dependencies
	devPods         *DevPods
	jobs            *Jobs
	workflowService *WorkflowService
}

func New(client kubernetes.Interface, dynamic dynamic.Interface, cfg *config.Config) *Services {
	shared := &dependencies{client: client, dynamic: dynamic, cfg: cfg}
	services := &Services{
		Jobs:            &Jobs{dependencies: shared},
		DevPods:         &DevPods{dependencies: shared},
		WorkflowService: &WorkflowService{dependencies: shared},
		Storage:         &Storage{dependencies: shared},
		Transfers:       &Transfers{dependencies: shared},
		Observer:        &Observer{dependencies: shared},
	}
	services.Jobs.storage = services.Storage
	services.Jobs.transfers = services.Transfers
	services.DevPods.jobs = services.Jobs
	services.DevPods.storage = services.Storage
	services.DevPods.transfers = services.Transfers
	services.DevPods.observer = services.Observer
	services.WorkflowService.jobs = services.Jobs
	services.WorkflowService.storage = services.Storage
	services.WorkflowService.transfers = services.Transfers
	services.Storage.transfers = services.Transfers
	services.Storage.jobs = services.Jobs
	services.Transfers.storage = services.Storage
	services.Observer.devPods = services.DevPods
	services.Observer.jobs = services.Jobs
	services.Observer.workflowService = services.WorkflowService
	return services
}
