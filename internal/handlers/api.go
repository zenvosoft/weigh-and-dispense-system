package handlers

import (
	"math"
	"net/http"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/domain"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/auth"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("POST /api/v1/scales/{code}/weight", auth.Operator, h.apiWeight)
	app.API("POST /api/v1/recipes", auth.Supervisor, h.apiRecipe)
	app.API("POST /api/v1/orders", auth.Supervisor, h.apiNewOrder)
	app.API("GET /api/v1/orders/{number}", auth.Viewer, h.apiOrder)
	app.API("GET /api/v1/containers/{label}", auth.Viewer, h.apiPart)
	app.API("GET /api/v1/stock", auth.Viewer, h.apiStock)
}

// apiWeight takes the weight that a scale shows, in the unit of the scale.
func (h *handler) apiWeight(c *web.Ctx) error {
	var in struct {
		Value  *float64 `json:"value"`
		Stable bool     `json:"stable"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if in.Value == nil || math.Abs(*in.Value) > 1e7 {
		return fault.Invalid("value", "Send value as a number.")
	}
	s, err := h.svc.LiveWeight(c.R.PathValue("code"), *in.Value, in.Stable)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"scale": s.Code, "kg": s.Live, "stable": s.LiveStable})
}

type apiContainer struct {
	Container string  `json:"container"`
	Batch     string  `json:"batch"`
	Material  string  `json:"material"`
	Lot       string  `json:"lot"`
	Kg        float64 `json:"kg"`
	State     string  `json:"state"`
	WeighedBy string  `json:"weighed_by"`
	WeighedAt string  `json:"weighed_at,omitempty"`
	CheckedBy string  `json:"checked_by,omitempty"`
}

func partJSON(r domain.PartRow) apiContainer {
	out := apiContainer{Container: r.Part.Number(), Batch: r.Order.Batch, Material: r.Material.Code, Lot: r.Lot.Number, Kg: r.Part.Net, State: r.Part.Status, WeighedBy: r.Part.WeighedBy, CheckedBy: r.Part.CheckedBy}
	if !r.Part.WeighedAt.IsZero() {
		out.WeighedAt = r.Part.WeighedAt.UTC().Format(time.RFC3339)
	}
	return out
}

type apiLine struct {
	Material   string         `json:"material"`
	Target     float64        `json:"target_kg"`
	Low        float64        `json:"low_kg"`
	High       float64        `json:"high_kg"`
	Weighed    float64        `json:"weighed_kg"` // at reference content
	Complete   bool           `json:"complete"`
	Containers []apiContainer `json:"containers"`
}

type apiOrder struct {
	Order  string    `json:"order"`
	Batch  string    `json:"batch"`
	Recipe string    `json:"recipe"`
	Size   float64   `json:"size_kg"`
	Due    string    `json:"due"`
	State  string    `json:"state"`
	Lines  []apiLine `json:"lines"`
}

func orderJSON(v domain.OrderView) apiOrder {
	out := apiOrder{Order: v.Order.Number(), Batch: v.Order.Batch, Recipe: v.Order.Recipe, Size: v.Order.Size, Due: web.FormatDate(v.Order.Due), State: v.Order.Status, Lines: []apiLine{}}
	for _, l := range v.Lines {
		x := apiLine{Material: l.Material.Code, Target: l.Line.Target, Low: l.Line.Low(), High: l.Line.High(), Weighed: l.Need.Counts, Complete: l.Need.Done, Containers: []apiContainer{}}
		for _, p := range l.Parts {
			x.Containers = append(x.Containers, partJSON(p))
		}
		out.Lines = append(out.Lines, x)
	}
	return out
}

// apiRecipe adds a recipe, or a new version when the code is known.
func (h *handler) apiRecipe(c *web.Ctx) error {
	var in struct {
		Code     string  `json:"code"`
		Name     string  `json:"name"`
		Size     float64 `json:"size_kg"`
		Sequence bool    `json:"sequence"`
		Lines    []struct {
			Material string  `json:"material"`
			Kg       float64 `json:"kg"`
		} `json:"lines"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	r := domain.Recipe{Code: strings.ToUpper(strings.TrimSpace(in.Code)), Name: strings.TrimSpace(in.Name), Size: in.Size, Sequence: in.Sequence, Active: true}
	if r.Code == "" || len(r.Code) > 20 || r.Name == "" || len(r.Name) > 80 || r.Size < 0.001 || r.Size > 1e6 {
		return fault.Invalid("code", "Send code, name and size_kg.")
	}
	list, err := h.svc.Recipes()
	if err != nil {
		return err
	}
	status := http.StatusCreated
	for _, x := range list {
		if strings.EqualFold(x.Recipe.Code, r.Code) {
			r.ID, status = x.Recipe.ID, http.StatusOK
		}
	}
	var text strings.Builder
	for i, l := range in.Lines {
		if strings.ContainsAny(l.Material, ",\r\n") || strings.TrimSpace(l.Material) == "" {
			return fault.Invalid("lines", "Line %d has no valid material.", i+1)
		}
		text.WriteString(l.Material + "," + kilos(l.Kg) + "\n")
	}
	if r.ID, err = h.svc.SaveRecipe(c.Actor(), r, text.String()); err != nil {
		return err
	}
	saved, err := h.recipe(r.ID)
	if err != nil {
		return err
	}
	return c.JSON(status, map[string]any{"code": r.Code, "version": saved.Recipe.Version, "lines": len(saved.Recipe.Lines)})
}

// apiNewOrder orders a batch, usually from the planning system.
func (h *handler) apiNewOrder(c *web.Ctx) error {
	var in struct {
		Recipe string  `json:"recipe"`
		Batch  string  `json:"batch"`
		Size   float64 `json:"size_kg"`
		Due    string  `json:"due"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	due, err := time.ParseInLocation("2006-01-02", in.Due, time.Local)
	if err != nil {
		return fault.Invalid("due", "Write due as a date: 2026-01-31.")
	}
	in.Batch = strings.ToUpper(strings.TrimSpace(in.Batch))
	if in.Batch == "" || len(in.Batch) > 40 || in.Size < 0.001 || in.Size > 1e6 {
		return fault.Invalid("batch", "Send a batch of 1 to 40 characters and size_kg from 0.001 to 1000000.")
	}
	o := domain.Order{Batch: in.Batch, Size: in.Size, Due: due}
	recipes, err := h.svc.Recipes()
	if err != nil {
		return err
	}
	for _, r := range recipes {
		if strings.EqualFold(r.Recipe.Code, in.Recipe) {
			o.RecipeID = r.Recipe.ID
		}
	}
	if o, err = h.svc.NewOrder(c.Actor(), o); err != nil {
		return err
	}
	v, err := h.svc.Order(o.ID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, orderJSON(v))
}

func (h *handler) apiOrder(c *web.Ctx) error {
	v, err := h.svc.FindOrder(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, orderJSON(v))
}

func (h *handler) apiPart(c *web.Ctx) error {
	p, err := h.svc.FindPart(c.R.PathValue("label"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, partJSON(p))
}

// apiStock lists lots with stock. ?material= takes a code.
func (h *handler) apiStock(c *web.Ctx) error {
	rows, err := h.svc.Lots("", "stock", 0)
	if err != nil {
		return err
	}
	type lot struct {
		Material string  `json:"material"`
		Lot      string  `json:"lot"`
		Kg       float64 `json:"kg"`
		State    string  `json:"state"`
		Expiry   string  `json:"expiry,omitempty"`
		Usable   bool    `json:"usable"`
	}
	out := []lot{}
	for _, r := range rows {
		if q := c.Query("material"); q == "" || strings.EqualFold(q, r.Material.Code) {
			out = append(out, lot{r.Material.Code, r.Lot.Number, r.Lot.OnHand, r.Lot.Status, web.FormatDate(r.Lot.Expiry), r.Usable})
		}
	}
	return c.JSON(http.StatusOK, map[string]any{"lots": out})
}
