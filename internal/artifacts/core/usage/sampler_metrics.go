package usage

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/trash"
)

type repositoryGroup struct {
	storageType string
	packageType string
}

type repositoryUsage struct {
	count, files, folders, bytes   int64
	maxFiles, maxFolders, maxBytes int64
}

func groupRepositories(rows []Row) map[repositoryGroup]repositoryUsage {
	groups := make(map[repositoryGroup]repositoryUsage)
	for _, row := range rows {
		if row.Key == trash.Repository && row.Type == "NA" {
			continue
		}
		key := repositoryGroup{storageType: row.Type, packageType: string(row.PackageType)}
		usage := groups[key]
		usage.count++
		usage.files += row.Files
		usage.folders += row.Folders
		usage.bytes += row.Bytes
		usage.maxFiles = max(usage.maxFiles, row.Files)
		usage.maxFolders = max(usage.maxFolders, row.Folders)
		usage.maxBytes = max(usage.maxBytes, row.Bytes)
		groups[key] = usage
	}
	return groups
}

// OBS-04: Storage usage snapshot.

// RegisterMetrics exposes completed snapshots and their age on m.
func (s *Sampler) RegisterMetrics(m metric.Meter) {
	binaries := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_binaries_total"))
	binaryBytes := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_binaries_size_bytes"))
	checkpoint := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_time_total"))
	files := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_files_total"))
	folders := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_folders_total"))
	size := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_size_bytes"))
	items := sampleMetric(m.Int64ObservableGauge("artifactweave.storage.items"))
	age := sampleMetric(m.Float64ObservableGauge("artifactweave.storage.sample.age", metric.WithUnit("s")))
	repositories := sampleMetric(m.Int64ObservableGauge("jfrt_repo_by_type_total"))
	repoCount := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_count_total"))
	repoFiles := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_files_total"))
	repoFolders := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_folders_total"))
	repoBytes := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_size_bytes"))
	repoMaxFiles := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_max_files_total"))
	repoMaxFolders := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_max_folders_total"))
	repoMaxBytes := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_repo_max_size_bytes"))
	sampleMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		snapshot := s.last.Load()
		if snapshot == nil {
			return nil
		}
		summary, at := snapshot.summary, snapshot.at
		observer.ObserveInt64(binaries, summary.BinariesCount)
		observer.ObserveInt64(binaryBytes, summary.BinariesSize)
		observer.ObserveInt64(checkpoint, at.UnixMilli())
		observer.ObserveInt64(files, summary.ArtifactsCount)
		observer.ObserveInt64(folders, summary.ItemsCount-summary.ArtifactsCount)
		observer.ObserveInt64(size, summary.ArtifactsSize)
		observer.ObserveInt64(items, summary.ItemsCount)
		observer.ObserveFloat64(age, time.Since(at).Seconds())
		for group, usage := range snapshot.repositories {
			storageLabels := metric.WithAttributes(
				attribute.String("type", group.storageType),
				attribute.String("package", repo.PackageTypeDisplayName(group.packageType)),
			)
			observer.ObserveInt64(repoCount, usage.count, storageLabels)
			observer.ObserveInt64(repoFiles, usage.files, storageLabels)
			observer.ObserveInt64(repoFolders, usage.folders, storageLabels)
			observer.ObserveInt64(repoBytes, usage.bytes, storageLabels)
			observer.ObserveInt64(repoMaxFiles, usage.maxFiles, storageLabels)
			observer.ObserveInt64(repoMaxFolders, usage.maxFolders, storageLabels)
			observer.ObserveInt64(repoMaxBytes, usage.maxBytes, storageLabels)
			// RepositoryMetricProvider counts configured classes. The storage
			// summary describes a remote repository by its cache instead.
			kind := group.storageType
			switch kind {
			case "LOCAL":
				kind = "Local"
			case "CACHE":
				kind = "Remote"
			case "VIRTUAL":
				kind = "Virtual"
			case "FEDERATED":
				kind = "Federated"
			}
			observer.ObserveInt64(repositories, usage.count, metric.WithAttributes(
				attribute.String("type", kind),
				attribute.String("package", repo.PackageTypeName(group.packageType)),
			))
		}
		return nil
	}, binaries, binaryBytes, checkpoint, files, folders, size, items, age,
		repositories, repoCount, repoFiles, repoFolders, repoBytes, repoMaxFiles, repoMaxFolders, repoMaxBytes,
	))
}

func sampleMetric[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}
