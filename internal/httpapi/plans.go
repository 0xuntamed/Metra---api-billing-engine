package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
)

// Prices go over the wire as decimal strings in major units (MR-2). Plain
// JSON numbers are accepted on input and read exactly, never as floats.

type tierJSON struct {
	UpTo      *decimal.Decimal `json:"up_to"`
	UnitPrice decimal.Decimal  `json:"unit_price"`
}

type componentJSON struct {
	ID        string           `json:"id,omitempty"`
	Name      string           `json:"name"`
	Model     string           `json:"model"`
	Meter     string           `json:"meter,omitempty"`
	Amount    *decimal.Decimal `json:"amount,omitempty"`
	UnitPrice *decimal.Decimal `json:"unit_price,omitempty"`
	Included  *decimal.Decimal `json:"included,omitempty"`
	Tiers     []tierJSON       `json:"tiers,omitempty"`
}

type versionJSON struct {
	ID            uuid.UUID        `json:"id"`
	Plan          string           `json:"plan"`
	Version       int              `json:"version"`
	Status        string           `json:"status"`
	MinimumCommit *decimal.Decimal `json:"minimum_commit"`
	CreatedAt     time.Time        `json:"created_at"`
	PublishedAt   *time.Time       `json:"published_at"`
	Components    []componentJSON  `json:"components"`
	Limits        []limitJSON      `json:"limits"`
}

// limitJSON is a meter limit in a plan version (FR-LIM-02).
type limitJSON struct {
	Meter     string           `json:"meter"`
	SoftLimit *decimal.Decimal `json:"soft_limit"`
	HardLimit *decimal.Decimal `json:"hard_limit"`
}

type planJSON struct {
	ID        uuid.UUID     `json:"id"`
	Key       string        `json:"key"`
	Name      string        `json:"name"`
	CreatedAt time.Time     `json:"created_at"`
	Versions  []versionJSON `json:"versions"`
}

func toVersionJSON(v plan.Version) versionJSON {
	out := versionJSON{
		ID: v.ID, Plan: v.PlanKey, Version: v.Version, Status: v.Status,
		MinimumCommit: v.MinimumCommit, CreatedAt: v.CreatedAt, PublishedAt: v.PublishedAt,
		Components: make([]componentJSON, len(v.Components)),
		Limits:     make([]limitJSON, len(v.Limits)),
	}
	for i, l := range v.Limits {
		out.Limits[i] = limitJSON{Meter: l.MeterKey, SoftLimit: l.Soft, HardLimit: l.Hard}
	}
	for i, c := range v.Components {
		cj := componentJSON{ID: c.ID, Name: c.Name, Model: string(c.Model), Meter: c.MeterKey}
		switch c.Model {
		case rating.Flat:
			cj.Amount = &c.Amount
		case rating.PerUnit:
			cj.UnitPrice, cj.Included = &c.UnitPrice, &c.Included
		default:
			cj.Included = &c.Included
			for _, t := range c.Tiers {
				cj.Tiers = append(cj.Tiers, tierJSON(t))
			}
		}
		out.Components[i] = cj
	}
	return out
}

func (c componentJSON) toRating() rating.Component {
	rc := rating.Component{Name: c.Name, Model: rating.Model(c.Model), MeterKey: c.Meter}
	if c.Amount != nil {
		rc.Amount = *c.Amount
	}
	if c.UnitPrice != nil {
		rc.UnitPrice = *c.UnitPrice
	}
	if c.Included != nil {
		rc.Included = *c.Included
	}
	for _, t := range c.Tiers {
		rc.Tiers = append(rc.Tiers, rating.Tier(t))
	}
	return rc
}

// createPlan handles POST /v1/plans.
func (h *handlers) createPlan(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	pl, err := h.plans.CreatePlan(r.Context(), p.TenantID, req.Key, req.Name)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, planJSON{ID: pl.ID, Key: pl.Key, Name: pl.Name, CreatedAt: pl.CreatedAt, Versions: []versionJSON{}})
}

// getPlan handles GET /v1/plans/{key}: the plan and all its versions.
func (h *handlers) getPlan(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	pl, err := h.plans.GetPlan(r.Context(), p.TenantID, r.PathValue("key"))
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	out := planJSON{ID: pl.ID, Key: pl.Key, Name: pl.Name, CreatedAt: pl.CreatedAt, Versions: make([]versionJSON, len(pl.Versions))}
	for i, v := range pl.Versions {
		out.Versions[i] = toVersionJSON(v)
	}
	writeJSON(w, http.StatusOK, out)
}

// createVersion handles POST /v1/plans/{key}/versions: the next version, as
// a draft, with all its components (FR-PLN-01, FR-PLN-02).
func (h *handlers) createVersion(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	var req struct {
		MinimumCommit *decimal.Decimal `json:"minimum_commit"`
		Components    []componentJSON  `json:"components"`
		Limits        []limitJSON      `json:"limits"`
	}
	if err := decodeJSON(w, r, &req, maxBodyBytes); err != nil {
		writeBodyError(w, err)
		return
	}
	in := plan.VersionInput{MinimumCommit: req.MinimumCommit, Components: make([]rating.Component, len(req.Components))}
	for _, l := range req.Limits {
		in.Limits = append(in.Limits, plan.Limit{MeterKey: l.Meter, Soft: l.SoftLimit, Hard: l.HardLimit})
	}
	for i, c := range req.Components {
		in.Components[i] = c.toRating()
	}
	v, err := h.plans.CreateVersion(r.Context(), p.TenantID, r.PathValue("key"), in)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toVersionJSON(v))
}

// getVersion handles GET /v1/plans/{key}/versions/{version}.
func (h *handlers) getVersion(w http.ResponseWriter, r *http.Request) {
	h.withVersion(w, r, h.plans.GetVersion)
}

// publishVersion handles POST /v1/plans/{key}/versions/{version}/publish.
// Publishing twice returns the same version.
func (h *handlers) publishVersion(w http.ResponseWriter, r *http.Request) {
	h.withVersion(w, r, h.plans.Publish)
}

func (h *handlers) withVersion(w http.ResponseWriter, r *http.Request,
	fn func(ctx context.Context, tenantID uuid.UUID, planKey string, n int) (plan.Version, error),
) {
	p, _ := auth.PrincipalFrom(r.Context())
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || n < 1 {
		notFound(w, r)
		return
	}
	v, err := fn(r.Context(), p.TenantID, r.PathValue("key"), n)
	if err != nil {
		writeServiceError(w, r, h.log, err)
		return
	}
	writeJSON(w, http.StatusOK, toVersionJSON(v))
}
