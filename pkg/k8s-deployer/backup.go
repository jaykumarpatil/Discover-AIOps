package k8sdeployer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	DefaultBackupCronJobName = "aiops-atomic-backup"
	DefaultBackupSchedule    = "0 */6 * * *"
	DefaultBackupImage       = "postgres:17-alpine"
	DefaultLiteBackupImage   = "alpine:3.21"
)

// BackupCronJobSpec configures the atomic backup batch/v1 CronJob (01 §5.1, 03 Phase 2/4).
type BackupCronJobSpec struct {
	Namespace     string          `json:"namespace"`
	Name          string          `json:"name"`
	Schedule      string          `json:"schedule"`
	Profile       PlatformProfile `json:"profile"`
	BackupImage   string          `json:"backup_image,omitempty"`
	PVCName       string          `json:"pvc_name,omitempty"`
	SQLitePath    string          `json:"sqlite_path,omitempty"`
	PostgresHost  string          `json:"postgres_host,omitempty"`
	PostgresDB    string          `json:"postgres_db,omitempty"`
	GiteaDataPath string          `json:"gitea_data_path,omitempty"`
	RetentionDays int             `json:"retention_days,omitempty"`
}

// BackupStatus is published to JetStream KV `aiops_health/backup_status` after each backup run.
type BackupStatus struct {
	Profile      PlatformProfile `json:"profile"`
	Status       string          `json:"status"` // "ok" | "failed"
	CompletedAt  time.Time       `json:"completed_at"`
	ArchivePath  string          `json:"archive_path,omitempty"`
	RootCASHA256 string          `json:"root_ca_sha256"`
	SizeBytes    int64           `json:"size_bytes,omitempty"`
	DurationMS   int64           `json:"duration_ms,omitempty"`
	Error        string          `json:"error,omitempty"`
}

// BuildBackupCronJob builds an atomic batch/v1 CronJob in aiops namespace under aiops-orchestrator-sa:
//   - lite: SQLite hot backup (`VACUUM INTO`) + Gitea snapshot + Root CA SHA-256 checksum
//   - ha:   PostgreSQL `pg_dump` + Gitea snapshot + Root CA SHA-256 checksum
func BuildBackupCronJob(spec BackupCronJobSpec) *batchv1.CronJob {
	if strings.TrimSpace(spec.Namespace) == "" {
		spec.Namespace = NamespaceAIOps
	}
	if strings.TrimSpace(spec.Name) == "" {
		spec.Name = DefaultBackupCronJobName
	}
	if strings.TrimSpace(spec.Schedule) == "" {
		spec.Schedule = DefaultBackupSchedule
	}
	if spec.Profile == "" {
		spec.Profile = ProfileLite
	}
	if spec.PVCName == "" {
		spec.PVCName = "aiops-backup-pvc"
	}
	if spec.SQLitePath == "" {
		spec.SQLitePath = "/data/aiops.db"
	}
	if spec.PostgresHost == "" {
		spec.PostgresHost = "postgres.storage.svc.cluster.local"
	}
	if spec.PostgresDB == "" {
		spec.PostgresDB = "aiops"
	}
	if spec.GiteaDataPath == "" {
		spec.GiteaDataPath = "/gitea-data"
	}
	if spec.RetentionDays <= 0 {
		spec.RetentionDays = 14
	}

	image := spec.BackupImage
	var script string
	if spec.Profile == ProfileHA {
		if image == "" {
			image = DefaultBackupImage
		}
		script = fmt.Sprintf(`set -euo pipefail
TS="$(date -u +%%Y%%m%%dT%%H%%M%%SZ)"
mkdir -p "/backup/${TS}"
pg_dump --host="%s" --dbname="%s" --format=custom --file="/backup/${TS}/postgres-${TS}.dump"
tar -czf "/backup/${TS}/gitea-${TS}.tar.gz" -C "%s" . || true
sha256sum /etc/ssl/aiops/ca.crt > "/backup/${TS}/root-ca.sha256"
find /backup -mindepth 1 -maxdepth 1 -type d -mtime +%d -exec rm -rf {} +
`, spec.PostgresHost, spec.PostgresDB, spec.GiteaDataPath, spec.RetentionDays)
	} else {
		if image == "" {
			image = DefaultLiteBackupImage
		}
		script = fmt.Sprintf(`set -euo pipefail
TS="$(date -u +%%Y%%m%%dT%%H%%M%%SZ)"
mkdir -p "/backup/${TS}"
sqlite3 "%s" "VACUUM INTO '/backup/${TS}/aiops-${TS}.db';"
tar -czf "/backup/${TS}/gitea-${TS}.tar.gz" -C "%s" . || true
sha256sum /etc/ssl/aiops/ca.crt > "/backup/${TS}/root-ca.sha256"
find /backup -mindepth 1 -maxdepth 1 -type d -mtime +%d -exec rm -rf {} +
`, spec.SQLitePath, spec.GiteaDataPath, spec.RetentionDays)
	}

	successLimit := int32(3)
	failedLimit := int32(3)
	labels := map[string]string{
		LabelAppName:      "aiops-backup",
		LabelManagedBy:    ManagedByValue,
		"aiops.io/profile": string(spec.Profile),
	}

	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      spec.Name,
			Namespace: spec.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.CronJobSpec{
			Schedule:                   spec.Schedule,
			ConcurrencyPolicy:          batchv1.ForbidConcurrent,
			SuccessfulJobsHistoryLimit: &successLimit,
			FailedJobsHistoryLimit:     &failedLimit,
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: labels},
						Spec: corev1.PodSpec{
							ServiceAccountName: SAOrchestrator,
							PriorityClassName:  PriorityClassBatchCI,
							RestartPolicy:      corev1.RestartPolicyOnFailure,
							Containers: []corev1.Container{
								{
									Name:    "backup",
									Image:   image,
									Command: []string{"/bin/sh", "-c", script},
									Env: []corev1.EnvVar{
										{Name: "AIOPS_BACKUP_PROFILE", Value: string(spec.Profile)},
										{Name: "SSL_CERT_FILE", Value: "/etc/ssl/aiops/ca.crt"},
									},
									VolumeMounts: []corev1.VolumeMount{
										{Name: "backup", MountPath: "/backup"},
										{Name: "root-ca", MountPath: "/etc/ssl/aiops", ReadOnly: true},
									},
								},
							},
							Volumes: []corev1.Volume{
								{
									Name: "backup",
									VolumeSource: corev1.VolumeSource{
										PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: spec.PVCName},
									},
								},
								rootCAVolume(),
							},
						},
					},
				},
			},
		},
	}
}

// ApplyBackupCronJob idempotently creates or updates the atomic backup CronJob.
func (c *Client) ApplyBackupCronJob(ctx context.Context, spec BackupCronJobSpec) (*batchv1.CronJob, error) {
	cj := BuildBackupCronJob(spec)
	existing, err := c.kube.BatchV1().CronJobs(cj.Namespace).Get(ctx, cj.Name, metav1.GetOptions{})
	var saved *batchv1.CronJob
	if err == nil {
		cj.ResourceVersion = existing.ResourceVersion
		saved, err = c.kube.BatchV1().CronJobs(cj.Namespace).Update(ctx, cj, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		saved, err = c.kube.BatchV1().CronJobs(cj.Namespace).Create(ctx, cj, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: apply backup cronjob %s/%s: %w", cj.Namespace, cj.Name, err)
	}
	return saved, nil
}

// PublishBackupStatus writes the backup status JSON into JetStream KV `aiops_health/backup_status`.
func PublishBackupStatus(ctx context.Context, kv events.KVStore, status BackupStatus) error {
	if kv == nil {
		return fmt.Errorf("%w: kv store is required", ErrInvalidSpec)
	}
	if status.CompletedAt.IsZero() {
		status.CompletedAt = time.Now().UTC()
	}
	data, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("k8s-deployer: marshal backup status: %w", err)
	}
	if _, err := kv.Put(ctx, events.BucketHealth, events.HealthKeyBackupStatus, data); err != nil {
		return fmt.Errorf("k8s-deployer: publish backup status to %s/%s: %w", events.BucketHealth, events.HealthKeyBackupStatus, err)
	}
	return nil
}
