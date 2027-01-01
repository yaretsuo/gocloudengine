package administration

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/yaretsuo/gocloudengine/internal/diagnostics"
	"github.com/yaretsuo/gocloudengine/internal/httpx"
	"github.com/yaretsuo/gocloudengine/internal/maintenance"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/upload"
)

// StatisticsOptions reads from the application's existing storage and reconciler.
type StatisticsOptions struct {
	Version    string
	StartedAt  time.Time
	Capacity   resource.Probe
	Reconciler *maintenance.UploadReconciler
}

// ReadRoutes attaches the statistics and audit API to the authenticated admin router.
func (c *Confirmations) ReadRoutes(r chi.Router, options StatisticsOptions) {
	r.Group(func(r chi.Router) {
		r.Use(noStore)
		r.Get("/overview", c.admin.overviewHTTP(options))
		r.Get("/runtime-sample", runtimeSampleHTTP())
		r.Get("/storage", c.admin.storageHTTP(options))
		r.Get("/security", c.admin.securityHTTP)
		r.Get("/audit", c.admin.auditHTTP)
	})
}

type accountTotals struct {
	Total             int64 `json:"total"`
	TotalExact        int64 `json:"total_exact,string"`
	Admins            int64 `json:"admins"`
	AdminsExact       int64 `json:"admins_exact,string"`
	ActiveAdmins      int64 `json:"active_admins"`
	ActiveAdminsExact int64 `json:"active_admins_exact,string"`
	Blocked           int64 `json:"blocked"`
	BlockedExact      int64 `json:"blocked_exact,string"`
}

func (a *accountTotals) fillExact() {
	a.TotalExact, a.AdminsExact = a.Total, a.Admins
	a.ActiveAdminsExact, a.BlockedExact = a.ActiveAdmins, a.Blocked
}

type overviewView struct {
	Version         *string                 `json:"version"`
	UptimeSeconds   *float64                `json:"uptime_seconds"`
	PostgreSQLReady bool                    `json:"postgresql_ready"`
	Accounts        *accountTotals          `json:"accounts"`
	Runtime         map[string]any          `json:"runtime"`
	DBPool          dbPoolView              `json:"db_pool"`
	AppCgroup       diagnostics.CgroupStats `json:"app_cgroup"`
}

type dbPoolView struct {
	MaxOpenConnections      int     `json:"max_open_connections"`
	MaxOpenConnectionsExact int     `json:"max_open_connections_exact,string"`
	OpenConnections         int     `json:"open_connections"`
	OpenConnectionsExact    int     `json:"open_connections_exact,string"`
	InUse                   int     `json:"in_use"`
	InUseExact              int     `json:"in_use_exact,string"`
	Idle                    int     `json:"idle"`
	IdleExact               int     `json:"idle_exact,string"`
	WaitCount               int64   `json:"wait_count,string"`
	WaitSeconds             float64 `json:"wait_seconds"`
}

func dbPoolStats(stats sql.DBStats) dbPoolView {
	return dbPoolView{
		MaxOpenConnections: stats.MaxOpenConnections, MaxOpenConnectionsExact: stats.MaxOpenConnections,
		OpenConnections: stats.OpenConnections, OpenConnectionsExact: stats.OpenConnections,
		InUse: stats.InUse, InUseExact: stats.InUse,
		Idle: stats.Idle, IdleExact: stats.Idle,
		WaitCount:   stats.WaitCount,
		WaitSeconds: stats.WaitDuration.Seconds(),
	}
}

func (s *Service) overviewHTTP(options StatisticsOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		probe, stop := context.WithTimeout(ctx, 3*time.Second)
		ready := upload.CheckReady(probe, s.db) == nil
		stop()

		result := overviewView{
			PostgreSQLReady: ready,
			Runtime:         diagnostics.RuntimeSnapshot(),
			DBPool:          dbPoolStats(s.db.Stats()),
			AppCgroup:       diagnostics.ApplicationCgroup(),
		}
		if options.Version != "" {
			result.Version = &options.Version
		}
		if !options.StartedAt.IsZero() {
			uptime := time.Since(options.StartedAt).Seconds()
			result.UptimeSeconds = &uptime
		}
		if ready {
			var totals accountTotals
			err := s.db.QueryRowContext(ctx, `SELECT count(*),
				count(*) FILTER (WHERE role='admin'),
				count(*) FILTER (WHERE role='admin' AND blocked_at IS NULL),
				count(*) FILTER (WHERE blocked_at IS NOT NULL) FROM users WHERE deleted_at IS NULL`).
				Scan(&totals.Total, &totals.Admins, &totals.ActiveAdmins, &totals.Blocked)
			if err != nil {
				httpx.WriteError(w, r, databaseError(ctx, err, "could not count accounts"))
				return
			}
			totals.fillExact()
			result.Accounts = &totals
		}
		httpx.JSON(w, http.StatusOK, result)
	}
}

type securityView struct {
	Accounts struct {
		accountTotals
		PasswordChangeRequired      int64 `json:"password_change_required"`
		PasswordChangeRequiredExact int64 `json:"password_change_required_exact,string"`
	} `json:"accounts"`
	TOTP struct {
		Enabled                   int64 `json:"enabled"`
		EnabledExact              int64 `json:"enabled_exact,string"`
		Disabled                  int64 `json:"disabled"`
		DisabledExact             int64 `json:"disabled_exact,string"`
		ActiveAdminsDisabled      int64 `json:"active_admins_disabled"`
		ActiveAdminsDisabledExact int64 `json:"active_admins_disabled_exact,string"`
	} `json:"totp"`
	Sessions struct {
		ActiveFamilies      int64 `json:"active_families"`
		ActiveFamiliesExact int64 `json:"active_families_exact,string"`
		MFAFamilies         int64 `json:"mfa_families"`
		MFAFamiliesExact    int64 `json:"mfa_families_exact,string"`
	} `json:"sessions"`
}

func (s *Service) securityHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var result securityView
	a, t, f := &result.Accounts, &result.TOTP, &result.Sessions
	err := s.db.QueryRowContext(ctx, `WITH accounts AS (
		SELECT count(*) AS total,
			count(*) FILTER (WHERE role='admin') AS admins,
			count(*) FILTER (WHERE role='admin' AND blocked_at IS NULL) AS active_admins,
			count(*) FILTER (WHERE blocked_at IS NOT NULL) AS blocked,
			count(*) FILTER (WHERE password_change_required) AS password_change_required,
			count(*) FILTER (WHERE COALESCE(otp_secret,'')<>'') AS totp_enabled,
			count(*) FILTER (WHERE role='admin' AND blocked_at IS NULL AND COALESCE(otp_secret,'')='') AS active_admins_without_totp
		FROM users WHERE deleted_at IS NULL
	), active_families AS (
		SELECT DISTINCT t.user_id,t.family_id,t.mfa
		FROM refresh_tokens t JOIN users u ON u.id=t.user_id
		WHERE `+activeSessionSQL+`
	), families AS (
		SELECT count(*) AS active,count(*) FILTER (WHERE mfa) AS mfa FROM active_families
	)
	SELECT a.total,a.admins,a.active_admins,a.blocked,a.password_change_required,
		a.totp_enabled,a.total-a.totp_enabled,a.active_admins_without_totp,f.active,f.mfa
	FROM accounts a CROSS JOIN families f`).
		Scan(&a.Total, &a.Admins, &a.ActiveAdmins, &a.Blocked, &a.PasswordChangeRequired,
			&t.Enabled, &t.Disabled, &t.ActiveAdminsDisabled, &f.ActiveFamilies, &f.MFAFamilies)
	if err != nil {
		httpx.WriteError(w, r, databaseError(ctx, err, "could not read security summary"))
		return
	}
	a.fillExact()
	a.PasswordChangeRequiredExact = a.PasswordChangeRequired
	t.EnabledExact, t.DisabledExact, t.ActiveAdminsDisabledExact = t.Enabled, t.Disabled, t.ActiveAdminsDisabled
	f.ActiveFamiliesExact, f.MFAFamiliesExact = f.ActiveFamilies, f.MFAFamilies
	httpx.JSON(w, http.StatusOK, result)
}

type storageAccount struct {
	ID            uuid.UUID `json:"id"`
	Email         string    `json:"email"`
	QuotaBytes    quotaJSON `json:"quota_bytes"`
	UsedBytes     string    `json:"used_bytes"`
	ReservedBytes string    `json:"reserved_bytes"`
}

type reconcilerView struct {
	SampledAt         time.Time `json:"sampled_at"`
	JournalBytes      int64     `json:"journal_bytes,string"`
	Rows              int64     `json:"rows"`
	RowsExact         int64     `json:"rows_exact,string"`
	Pending           int64     `json:"pending"`
	PendingExact      int64     `json:"pending_exact,string"`
	Committed         int64     `json:"committed"`
	CommittedExact    int64     `json:"committed_exact,string"`
	Aborted           int64     `json:"aborted"`
	AbortedExact      int64     `json:"aborted_exact,string"`
	PendingDue        int64     `json:"pending_due"`
	PendingDueExact   int64     `json:"pending_due_exact,string"`
	CleanupDue        int64     `json:"cleanup_due"`
	CleanupDueExact   int64     `json:"cleanup_due_exact,string"`
	Overdue           int64     `json:"overdue"`
	OverdueExact      int64     `json:"overdue_exact,string"`
	QuotaReserveBytes int64     `json:"quota_reserved_bytes,string"`
	DiskReserveBytes  int64     `json:"disk_reserved_bytes,string"`
	PendingLagSeconds float64   `json:"pending_lag_seconds"`
	CleanupLagSeconds float64   `json:"cleanup_lag_seconds"`
}

type storageView struct {
	page[storageAccount]
	AvailableBytes  *uint64         `json:"available_bytes,string"`
	AvailableInodes *uint64         `json:"available_inodes,string"`
	Reconciler      *reconcilerView `json:"reconciler"`
}

func (s *Service) storageHTTP(options StatisticsOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, filters, err := readAccountPage(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		accounts, err := s.storageAccounts(ctx, p, filters)
		if err != nil {
			httpx.WriteError(w, r, databaseError(ctx, err, "could not read account storage"))
			return
		}
		result := storageView{page: accounts}
		if options.Capacity != nil {
			if capacity, err := options.Capacity(); err == nil {
				result.AvailableBytes = &capacity.Bytes
				if capacity.InodesKnown {
					result.AvailableInodes = &capacity.Inodes
				}
			}
		}
		if options.Reconciler != nil {
			sample := options.Reconciler.Metrics()
			if !sample.SampledAt.IsZero() {
				j := sample.Journal
				result.Reconciler = &reconcilerView{
					SampledAt: sample.SampledAt.UTC(), JournalBytes: j.Bytes,
					Rows: j.Rows, Pending: j.Pending, Committed: j.Committed, Aborted: j.Aborted,
					RowsExact: j.Rows, PendingExact: j.Pending, CommittedExact: j.Committed, AbortedExact: j.Aborted,
					PendingDue: j.PendingDue, CleanupDue: j.CleanupDue, Overdue: j.Overdue,
					PendingDueExact: j.PendingDue, CleanupDueExact: j.CleanupDue, OverdueExact: j.Overdue,
					QuotaReserveBytes: j.ReservedBytes, DiskReserveBytes: j.DiskReservedBytes,
					PendingLagSeconds: j.PendingLag.Seconds(), CleanupLagSeconds: j.CleanupLag.Seconds(),
				}
			}
		}
		httpx.JSON(w, http.StatusOK, result)
	}
}

func (s *Service) storageAccounts(ctx context.Context, p pageRequest, filters accountFilters) (page[storageAccount], error) {
	// Aggregate trash and pending reservations independently in one snapshot.
	// A02's commit publishes the file and releases the quota reservation atomically.
	// The extra owner is only a pagination sentinel and needs no usage calculation.
	rows, err := s.db.QueryContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT id,email,quota_bytes `+accountPageSQL+`
	), owners AS MATERIALIZED (
		SELECT id FROM candidates ORDER BY id LIMIT $6
	), used AS (
		SELECT f.owner_id,sum(f.size) AS bytes FROM owners JOIN file_versions f ON f.owner_id=owners.id
		GROUP BY f.owner_id
	), reserved AS (
		SELECT o.owner_id,sum(o.reserved_bytes) AS bytes
		FROM owners JOIN upload_operations o ON o.owner_id=owners.id AND o.state='pending'
		GROUP BY o.owner_id
	)
	SELECT c.id,c.email,c.quota_bytes,COALESCE(u.bytes,0)::text,COALESCE(r.bytes,0)::text
	FROM candidates c LEFT JOIN used u ON u.owner_id=c.id LEFT JOIN reserved r ON r.owner_id=c.id
	ORDER BY c.id`, p.after, filters.search, filters.role, filters.blocked, p.limit+1, p.limit)
	if err != nil {
		return page[storageAccount]{}, err
	}
	return collectPage(rows, p.limit, func(row *sql.Rows) (storageAccount, uuid.UUID, error) {
		var item storageAccount
		err := row.Scan(&item.ID, &item.Email, &item.QuotaBytes, &item.UsedBytes, &item.ReservedBytes)
		return item, item.ID, err
	})
}
