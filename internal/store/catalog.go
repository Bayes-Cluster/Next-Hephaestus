package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/config"
	"github.com/Bayes-Cluster/Next-Hephaestus/pkg/api"
)

type Catalog struct {
	Images  []config.Image   `json:"images"`
	Flavors []api.FlavorInfo `json:"flavors"`
	Version int64            `json:"rate_version"`
}

func ResolveCatalog(ctx context.Context, db *Store, cfg *config.Config) (Catalog, error) {
	if db == nil {
		return Catalog{Images: cfg.Images, Flavors: cfg.Flavors}, nil
	}
	return db.Catalog(ctx)
}

func (s *Store) SeedCatalog(ctx context.Context, cfg *config.Config) error {
	return s.catalogWrite(ctx, func(tx *sql.Tx) error {
		var version int64
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(version),0) FROM rate_card_versions").Scan(&version); err != nil || version != 0 {
			return err
		}
		for _, image := range cfg.Images {
			if err := s.writeImage(ctx, tx, image, "seed"); err != nil {
				return err
			}
		}
		for i, flavor := range cfg.Flavors {
			if err := s.writeFlavor(ctx, tx, flavor, "seed", i); err != nil {
				return err
			}
		}
		_, err := s.newRateVersion(ctx, tx, api.RateCard{Currency: cfg.Billing.Currency, UnitRates: cfg.Billing.RateCard}, "system")
		return err
	})
}

func (s *Store) catalogWrite(ctx context.Context, run func(*sql.Tx) error) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if s.postgres {
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(703046422)"); err != nil {
				return err
			}
		}
		return run(tx)
	})
}

func (s *Store) Catalog(ctx context.Context) (Catalog, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if s.postgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return Catalog{}, err
	}
	defer tx.Rollback()
	catalog := Catalog{Images: []config.Image{}, Flavors: []api.FlavorInfo{}}
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(version),0) FROM rate_card_versions").Scan(&catalog.Version); err != nil {
		return catalog, err
	}
	catalog.Images, err = loadCatalogRows(ctx, tx, "SELECT name,image,description,default_ports_json,devpod_command_json FROM catalog_images ORDER BY name", func(row scanner) (i config.Image, err error) {
		var ports, command string
		err = row.Scan(&i.Name, &i.Image, &i.Description, &ports, &command)
		if err == nil {
			err = errors.Join(json.Unmarshal([]byte(ports), &i.DefaultPorts), json.Unmarshal([]byte(command), &i.DevPodCommand))
		}
		return
	})
	if err != nil {
		return catalog, err
	}
	catalog.Flavors, err = loadCatalogRows(ctx, tx, "SELECT "+flavorColumns+" FROM catalog_flavors ORDER BY sort_order,name", scanFlavor)
	if err != nil {
		return catalog, err
	}
	return catalog, tx.Commit()
}

func loadCatalogRows[T any](ctx context.Context, tx *sql.Tx, query string, scan func(scanner) (T, error)) ([]T, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []T{}
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

const flavorColumns = "name,description,cpu,memory,gpu_count,gpu_memory_mb,gpu_cores_pct,gpu_resource,hourly_rate_micros,supported_kinds_json,max_shm_size,max_scratch_size,card_memory_mib,isolation_profile,runtime_class,node_selector_json,tolerations_json"

func scanFlavor(row scanner) (f api.FlavorInfo, err error) {
	var kinds, nodes, tolerations string
	err = row.Scan(&f.Name, &f.Description, &f.CPU, &f.Memory, &f.GPU, &f.GPUMemMiB, &f.GPUCores, &f.MIGResource,
		&f.HourlyRateMicros, &kinds, &f.MaxSHMSize, &f.MaxScratchSize, &f.CardMemoryMiB, &f.IsolationProfile, &f.RuntimeClass, &nodes, &tolerations)
	if err == nil {
		err = errors.Join(json.Unmarshal([]byte(kinds), &f.SupportedKinds), json.Unmarshal([]byte(nodes), &f.NodeSelector), json.Unmarshal([]byte(tolerations), &f.Tolerations))
	}
	return
}

// These catalog fields contain only strings, integers, and structs made from those types.
func catalogJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func catalogMutation(result sql.Result, err error, operation string) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 0 || operation == "seed" {
		return err
	}
	if operation == "create" {
		return api.Error{Code: "ALREADY_EXISTS", Message: "catalog entry already exists"}
	}
	return api.Error{Code: "NOT_FOUND", Message: "catalog entry not found"}
}

func (s *Store) writeImage(ctx context.Context, tx *sql.Tx, img config.Image, operation string) error {
	query := "INSERT INTO catalog_images (image,description,default_ports_json,devpod_command_json,updated_at,name) VALUES (?,?,?,?,?,?) ON CONFLICT (name) DO NOTHING"
	if operation == "update" {
		query = "UPDATE catalog_images SET image=?,description=?,default_ports_json=?,devpod_command_json=?,updated_at=? WHERE name=?"
	}
	result, err := tx.ExecContext(ctx, s.bind(query), img.Image, img.Description, catalogJSON(img.DefaultPorts), catalogJSON(img.DevPodCommand), time.Now().Unix(), img.Name)
	return catalogMutation(result, err, operation)
}

func (s *Store) writeFlavor(ctx context.Context, tx *sql.Tx, f api.FlavorInfo, operation string, order int) error {
	query := "INSERT INTO catalog_flavors (description,cpu,memory,gpu_count,gpu_memory_mb,gpu_cores_pct,gpu_resource,hourly_rate_micros,supported_kinds_json,max_shm_size,max_scratch_size,card_memory_mib,isolation_profile,runtime_class,node_selector_json,tolerations_json,updated_at,name,sort_order) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (name) DO NOTHING"
	args := []any{f.Description, f.CPU, f.Memory, f.GPU, f.GPUMemMiB, f.GPUCores, f.MIGResource, f.HourlyRateMicros,
		catalogJSON(f.SupportedKinds), f.MaxSHMSize, f.MaxScratchSize, f.CardMemoryMiB, f.IsolationProfile, f.RuntimeClass,
		catalogJSON(f.NodeSelector), catalogJSON(f.Tolerations), time.Now().Unix(), f.Name}
	if operation == "update" {
		query = "UPDATE catalog_flavors SET description=?,cpu=?,memory=?,gpu_count=?,gpu_memory_mb=?,gpu_cores_pct=?,gpu_resource=?,hourly_rate_micros=?,supported_kinds_json=?,max_shm_size=?,max_scratch_size=?,card_memory_mib=?,isolation_profile=?,runtime_class=?,node_selector_json=?,tolerations_json=?,updated_at=? WHERE name=?"
	} else {
		args = append(args, order)
	}
	result, err := tx.ExecContext(ctx, s.bind(query), args...)
	return catalogMutation(result, err, operation)
}

func (s *Store) MutateImage(ctx context.Context, image config.Image, operation, actor string) error {
	return s.catalogWrite(ctx, func(tx *sql.Tx) error {
		if operation == "delete" {
			result, err := tx.ExecContext(ctx, s.bind("DELETE FROM catalog_images WHERE name=?"), image.Name)
			if err := catalogMutation(result, err, operation); err != nil {
				return err
			}
		} else if err := s.writeImage(ctx, tx, image, operation); err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "catalog.image."+operation, image.Name, "{}")
	})
}

func (s *Store) MutateFlavor(ctx context.Context, flavor api.FlavorInfo, operation, actor string, fallback api.RateCard) error {
	return s.catalogWrite(ctx, func(tx *sql.Tx) error {
		var previous *int64
		if operation == "update" {
			if err := tx.QueryRowContext(ctx, s.bind("SELECT hourly_rate_micros FROM catalog_flavors WHERE name=?"), flavor.Name).Scan(&previous); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return api.Error{Code: "NOT_FOUND", Message: "catalog entry not found"}
				}
				return err
			}
		}
		if operation == "delete" {
			// An unknown flavor answers 404 before the last-flavor guard can answer 409 for it.
			var total int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM catalog_flavors").Scan(&total); err != nil {
				return err
			}
			var matching int
			if err := tx.QueryRowContext(ctx, s.bind("SELECT COUNT(*) FROM catalog_flavors WHERE name=?"), flavor.Name).Scan(&matching); err != nil {
				return err
			}
			if matching == 0 {
				return api.Error{Code: "NOT_FOUND", Message: "catalog entry not found"}
			}
			// The cluster starts with at least one flavor; the last one stays.
			if total <= 1 {
				return api.Error{Code: "CONFLICT", Message: "the last flavor cannot be deleted"}
			}
			result, err := tx.ExecContext(ctx, s.bind("DELETE FROM catalog_flavors WHERE name=?"), flavor.Name)
			if err := catalogMutation(result, err, operation); err != nil {
				return err
			}
		} else if err := s.writeFlavor(ctx, tx, flavor, operation, 1<<30); err != nil {
			return err
		}
		if operation != "update" || !sameRate(previous, flavor.HourlyRateMicros) {
			active, err := scanRate(tx.QueryRowContext(ctx, "SELECT "+rateColumns+" FROM rate_card_versions ORDER BY version DESC LIMIT 1"))
			if err == nil {
				fallback = active.RateCard
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := s.newRateVersion(ctx, tx, fallback, actor); err != nil {
				return err
			}
		}
		return s.audit(ctx, tx, actor, "catalog.flavor."+operation, flavor.Name, "{}")
	})
}

func sameRate(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

const rateColumns = "version,currency,cpu_core_hour_micros,memory_gib_hour_micros,gpu_hour_micros,storage_gib_day_micros,flavor_rates_json,created_by,created_at"

func scanRate(row scanner) (v api.RateCardVersion, err error) {
	var flavors string
	var created int64
	err = row.Scan(&v.Version, &v.Currency, &v.CPUCoreHourMicros, &v.MemoryGiBHourMicros, &v.GPUHourMicros, &v.StorageGiBDayMicros, &flavors, &v.CreatedBy, &created)
	if err == nil {
		v.CreatedAt = time.Unix(created, 0).UTC()
		err = json.Unmarshal([]byte(flavors), &v.FlavorRates)
	}
	return
}

// RateVersion uses zero to select the active version.
func (s *Store) RateVersion(ctx context.Context, version int64) (api.RateCardVersion, error) {
	if version == 0 {
		return scanRate(s.db.QueryRowContext(ctx, "SELECT "+rateColumns+" FROM rate_card_versions ORDER BY version DESC LIMIT 1"))
	}
	return scanRate(s.db.QueryRowContext(ctx, s.bind("SELECT "+rateColumns+" FROM rate_card_versions WHERE version=?"), version))
}

func (s *Store) RateHistory(ctx context.Context) (versions []api.RateCardVersion, err error) {
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		versions, err = loadCatalogRows(ctx, tx, "SELECT "+rateColumns+" FROM rate_card_versions ORDER BY version DESC", scanRate)
		return err
	})
	return
}

func (s *Store) UpdateRates(ctx context.Context, card api.RateCard, actor string) (v api.RateCardVersion, err error) {
	err = s.catalogWrite(ctx, func(tx *sql.Tx) error {
		v, err = s.newRateVersion(ctx, tx, card, actor)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, actor, "billing.rates.update", "rate_card", catalogJSON(v.Version))
	})
	return
}

func (s *Store) newRateVersion(ctx context.Context, tx *sql.Tx, card api.RateCard, actor string) (api.RateCardVersion, error) {
	type flavorRate struct {
		name string
		rate *int64
	}
	values, err := loadCatalogRows(ctx, tx, "SELECT name,hourly_rate_micros FROM catalog_flavors", func(row scanner) (f flavorRate, err error) {
		err = row.Scan(&f.name, &f.rate)
		return
	})
	if err != nil {
		return api.RateCardVersion{}, err
	}
	v := api.RateCardVersion{RateCard: card, FlavorRates: make(map[string]*int64, len(values)), CreatedBy: actor, CreatedAt: time.Now().UTC().Truncate(time.Second)}
	for _, f := range values {
		v.FlavorRates[f.name] = f.rate
	}
	if v.Currency == "" {
		v.Currency = "USD"
	}
	err = tx.QueryRowContext(ctx, s.bind("INSERT INTO rate_card_versions ("+rateColumns+") SELECT COALESCE(MAX(version),0)+1,?,?,?,?,?,?,?,? FROM rate_card_versions RETURNING version"),
		v.Currency, v.CPUCoreHourMicros, v.MemoryGiBHourMicros, v.GPUHourMicros, v.StorageGiBDayMicros, catalogJSON(v.FlavorRates), v.CreatedBy, v.CreatedAt.Unix()).Scan(&v.Version)
	return v, err
}
