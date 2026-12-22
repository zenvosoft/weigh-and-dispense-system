package handlers

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"zenvosoft.com/weigh-and-dispense-system/internal/domain"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/auth"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/web"
)

var lotStates = []web.Option{
	{Value: "stock", Label: "With stock"}, {Value: "usable", Label: "Usable"}, {Value: domain.LotQuarantine, Label: "Quarantine"},
	{Value: domain.LotReleased, Label: "Released"}, {Value: domain.LotBlocked, Label: "Blocked"}, {Value: "expired", Label: "Expired with stock"},
}

func (h *handler) lotList(c *web.Ctx) error {
	rows, err := h.svc.Lots(c.Query("q"), c.Query("state"), queryID(c, "material"))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("lots", "Lots", struct {
		page
		Q, State, Query string
		States          []web.Option
		Rows            []domain.LotRow
		Pager           web.Pager
	}{page{}, c.Query("q"), c.Query("state"), c.R.URL.RawQuery, lotStates, items, pager})
}

func (h *handler) lotCSV(c *web.Ctx) error {
	rows, err := h.svc.Lots(c.Query("q"), c.Query("state"), queryID(c, "material"))
	if err != nil {
		return err
	}
	out := make([][]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, []string{r.Material.Code, r.Material.Name, r.Lot.Number, r.Lot.Status, web.FormatDate(r.Lot.Expiry), kilos(r.Lot.Received), kilos(r.Lot.OnHand), shown(r.Lot.Assay), r.Lot.Place, strconv.FormatBool(r.Usable)})
	}
	return c.CSV("lots.csv", []string{"Material", "Name", "Lot", "State", "Expiry", "Received kg", "Stock kg", "Content %", "Place", "Usable"}, out)
}

type lotFormData struct {
	F         *web.Form
	Editing   bool
	Number    string
	Materials []web.Option
}

func (h *handler) lotPage(f *web.Form) (lotFormData, error) {
	d := lotFormData{F: f}
	list, err := h.svc.Materials()
	for _, m := range list {
		if m.Active {
			label := m.Label()
			if m.Assay > 0 {
				label += ", content needed"
			}
			d.Materials = append(d.Materials, web.Option{Value: web.IDString(m.ID), Label: label})
		}
	}
	return d, err
}

func (h *handler) lotForm(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	d, err := h.lotPage(web.NewForm(map[string]string{"material_id": c.Query("material")}))
	if err != nil {
		return err
	}
	if id != 0 {
		v, err := h.svc.Lot(id)
		if err != nil {
			return err
		}
		d.Editing, d.Number = true, v.Lot.Number
		d.F = web.NewForm(map[string]string{"expiry": web.FormatDate(v.Lot.Expiry), "assay": shown(v.Lot.Assay), "place": v.Lot.Place})
	}
	return c.Render("lot_form", "Lot", d)
}

func (h *handler) lotSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	l := domain.Lot{Expiry: f.Date("expiry", "Expiry", false), Assay: f.Float("assay", "Content", 0, 200, false), Place: f.Text("place", "Place", 60, false)}
	if l.ID = id; id == 0 {
		l.MaterialID, l.Number, l.Received = f.ID("material_id", "Material", true), strings.ToUpper(f.Text("number", "Lot number", 40, true)), f.Float("received", "Quantity", 0.000001, 1e6, true)
		if f.Bool("released") && c.User.Can(auth.Supervisor) {
			l.Status = domain.LotReleased
		}
	}
	if f.OK() {
		if id == 0 {
			id, err = h.svc.SaveLot(c.Actor(), l)
		} else {
			err = h.svc.EditLot(c.Actor(), l)
		}
		if err == nil {
			return c.Redirect(lotPath(id), "ok", "Lot saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.lotPage(f)
	if err != nil {
		return err
	}
	d.Editing = l.ID != 0
	return c.RenderInvalid("lot_form", "Lot", d)
}

func (h *handler) lotShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Lot(id)
	if err != nil {
		return err
	}
	return c.Render("lot", "Lot "+v.Lot.Number, struct {
		page
		domain.LotView
	}{page{}, v})
}

func (h *handler) lotLabel(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Lot(id)
	if err != nil {
		return err
	}
	bars, err := code39(v.Lot.Number)
	if err != nil {
		return err
	}
	set, err := h.svc.Settings()
	if err != nil {
		return err
	}
	lines := []string{"Received " + domain.Weight(v.Lot.Received)}
	if !v.Lot.Expiry.IsZero() {
		lines = append(lines, "Use by "+v.Lot.Expiry.Local().Format("2 Jan 2006"))
	}
	if len(v.Material.Allergens) > 0 {
		lines = append(lines, "Contains: "+strings.Join(v.Material.Allergens, ", "))
	}
	return c.Render("labels", "Label for lot "+v.Lot.Number, labelPage{Back: lotPath(id), Site: set.Site,
		Labels: []label{{Head: v.Material.Label(), Big: "Lot " + v.Lot.Number, Bars: bars, Code: v.Lot.Number, Lines: lines}}})
}

func (h *handler) lotStatus(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	status, reason := f.Text("status", "State", 20, true), f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.SetLotStatus(c.Actor(), id, status, reason); err != nil {
		return err
	}
	return c.Redirect(lotPath(id), "ok", "State changed.")
}

func (h *handler) lotCount(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	kg, reason := f.Float("kg", "Stock", 0, 1e6, true), f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.CountLot(c.Actor(), id, kg, reason); err != nil {
		return err
	}
	return c.Redirect(lotPath(id), "ok", "Stock corrected.")
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("import", "Import lots", web.NewForm(nil))
}

func (h *handler) importSave(c *web.Ctx) error {
	f := c.Form()
	text := f.Get("text")
	var err error
	if text == "" {
		var data []byte
		data, err = c.Upload("file")
		text = string(data)
	}
	n := 0
	if err == nil {
		n, err = h.svc.ImportLots(c.Actor(), text)
	}
	if err == nil {
		return c.Redirect("/lots?state=quarantine", "ok", fmt.Sprintf("%d lots added in quarantine.", n))
	}
	if !f.Absorb(err) {
		return err
	}
	return c.RenderInvalid("import", "Import lots", f)
}

func (h *handler) equipment(c *web.Ctx) error {
	booths, scales, err := h.svc.Equipment()
	if err != nil {
		return err
	}
	return c.Render("equipment", "Booths and scales", struct {
		page
		Booths []domain.BoothRow
		Scales []domain.ScaleRow
	}{page{}, booths, scales})
}

type boothData struct {
	F       *web.Form
	Editing bool
}

func (h *handler) boothForm(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	d := boothData{F: web.NewForm(nil), Editing: id != 0}
	if id != 0 {
		booths, _, err := h.svc.Equipment()
		if err != nil {
			return err
		}
		i := slices.IndexFunc(booths, func(b domain.BoothRow) bool { return b.Booth.ID == id })
		if i < 0 {
			return store.ErrNotFound
		}
		b := booths[i].Booth
		d.F = web.NewForm(map[string]string{"code": b.Code, "name": b.Name, "active": web.Checked(b.Active)})
	}
	return c.Render("booth_form", "Booth", d)
}

func (h *handler) boothSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	b := domain.Booth{Code: strings.ToUpper(f.Text("code", "Code", 20, true)), Name: f.Text("name", "Name", 60, true), Active: f.Bool("active")}
	b.ID = id
	if f.OK() {
		err := h.svc.SaveBooth(c.Actor(), b)
		if err == nil {
			return c.Redirect("/equipment", "ok", "Booth "+b.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("booth_form", "Booth", boothData{f, id != 0})
}

func (h *handler) boothClean(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.CleanBooth(c.Actor(), id, c.Form().Get("kind")); err != nil {
		return err
	}
	return c.Redirect("/equipment", "ok", "Cleaning recorded.")
}

type scaleFormData struct {
	F       *web.Form
	Editing bool
	Booths  []web.Option
	Units   []web.Option
}

var units = []web.Option{{Value: "kg", Label: "kg"}, {Value: "g", Label: "g"}}

func (h *handler) scalePage(f *web.Form, editing bool) (scaleFormData, error) {
	d := scaleFormData{F: f, Editing: editing, Units: units}
	booths, _, err := h.svc.Equipment()
	for _, b := range booths {
		if b.Booth.Active {
			d.Booths = append(d.Booths, web.Option{Value: web.IDString(b.Booth.ID), Label: b.Booth.Label()})
		}
	}
	return d, err
}

func (h *handler) scaleForm(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"unit": "kg"})
	if id != 0 {
		r, err := h.svc.Scale(id)
		if err != nil {
			return err
		}
		s := r.Scale
		show := func(kg float64) string { return shown(s.FromKg(kg)) }
		f = web.NewForm(map[string]string{"code": s.Code, "name": s.Name, "booth_id": web.IDString(s.BoothID), "unit": s.Unit, "min": show(s.Min), "max": show(s.Max), "division": show(s.Division),
			"check_weight": show(s.CheckWeight), "check_tol": show(s.CheckTol), "connected": web.Checked(s.Connected), "active": web.Checked(s.Active)})
	}
	d, err := h.scalePage(f, id != 0)
	if err != nil {
		return err
	}
	return c.Render("scale_form", "Scale", d)
}

func (h *handler) scaleSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	s := domain.Scale{Code: strings.ToUpper(f.Text("code", "Code", 20, true)), Name: f.Text("name", "Name", 60, true), BoothID: f.ID("booth_id", "Booth", true), Unit: f.Choice("unit", "Unit", units, true),
		Connected: f.Bool("connected"), Active: f.Bool("active")}
	s.ID = id
	weight := func(name, label string) float64 { return s.ToKg(f.Float(name, label, 0, 1e7, true)) }
	s.Min, s.Max, s.Division, s.CheckWeight, s.CheckTol = weight("min", "Smallest weight"), weight("max", "Highest weight"), weight("division", "Division"), weight("check_weight", "Test weight"), weight("check_tol", "Tolerance of the check")
	if f.OK() {
		err := h.svc.SaveScale(c.Actor(), s)
		if err == nil {
			return c.Redirect("/equipment", "ok", "Scale "+s.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.scalePage(f, id != 0)
	if err != nil {
		return err
	}
	return c.RenderInvalid("scale_form", "Scale", d)
}

type scaleData struct {
	page
	domain.ScaleRow
	F     *web.Form
	Pager web.Pager
}

func (h *handler) scaleView(c *web.Ctx, f *web.Form) (scaleData, error) {
	id, err := c.PathID()
	if err != nil {
		return scaleData{}, err
	}
	r, err := h.svc.Scale(id)
	d := scaleData{page{}, r, f, web.Pager{}}
	d.Checks, d.Pager = web.Paginate(c, r.Checks, 25)
	return d, err
}

func (h *handler) scaleShow(c *web.Ctx) error {
	d, err := h.scaleView(c, web.NewForm(map[string]string{"zero": "0"}))
	if err != nil {
		return err
	}
	return c.Render("scale", "Scale "+d.Scale.Code, d)
}

func (h *handler) scaleCheck(c *web.Ctx) error {
	f := c.Form()
	d, err := h.scaleView(c, f)
	if err != nil {
		return err
	}
	zero, reading, note := f.Float("zero", "Empty scale", -1e6, 1e6, true), f.Float("reading", "Test weight", -1e6, 1e7, true), f.Text("note", "Note", 200, false)
	if f.OK() {
		ok, err := h.svc.CheckScale(c.Actor(), d.Scale.ID, d.Scale.ToKg(zero), d.Scale.ToKg(reading), note)
		if err == nil {
			path := fmt.Sprintf("/scales/%d", d.Scale.ID)
			if !ok {
				return c.Redirect(path, "warn", "The check failed. The scale is blocked until a check passes.")
			}
			return c.Redirect(path, "ok", "The check passed.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("scale", "Scale "+d.Scale.Code, d)
}

type materialData struct {
	F       *web.Form
	Editing bool
}

func (h *handler) materialList(c *web.Ctx) error {
	list, err := h.svc.Materials()
	if err != nil {
		return err
	}
	q := strings.ToLower(c.Query("q"))
	list = slices.DeleteFunc(list, func(m domain.Material) bool {
		return !strings.Contains(strings.ToLower(m.Label()+" "+strings.Join(m.Allergens, " ")), q)
	})
	items, pager := web.Paginate(c, list, 25)
	return c.Render("materials", "Materials", struct {
		Q     string
		Rows  []domain.Material
		Pager web.Pager
	}{c.Query("q"), items, pager})
}

func (h *handler) materialForm(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	d := materialData{F: web.NewForm(map[string]string{"plus": "1", "minus": "1"}), Editing: id != 0}
	if id != 0 {
		m, err := h.svc.Material(id)
		if err != nil {
			return err
		}
		d.F = web.NewForm(map[string]string{"code": m.Code, "name": m.Name, "plus": web.FormatFloat(m.Plus), "minus": web.FormatFloat(m.Minus), "critical": web.Checked(m.Critical), "assay": shown(m.Assay),
			"allergens": strings.Join(m.Allergens, ", "), "care": m.Care, "active": web.Checked(m.Active)})
	}
	return c.Render("material_form", "Material", d)
}

func (h *handler) materialSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	m := domain.Material{Code: strings.ToUpper(f.Text("code", "Code", 20, true)), Name: f.Text("name", "Name", 80, true), Plus: f.Float("plus", "Tolerance above", 0.001, 50, true), Minus: f.Float("minus", "Tolerance below", 0.001, 50, true),
		Critical: f.Bool("critical"), Assay: f.Float("assay", "Reference content", 0, 200, false), Care: f.Text("care", "Protection", 200, false), Active: f.Bool("active")}
	m.ID = id
	allergens := f.Text("allergens", "Allergens", 200, false)
	if strings.Contains(m.Code, ",") {
		f.Fail("code", "The code must not contain a comma.")
	}
	if f.OK() {
		err := h.svc.SaveMaterial(c.Actor(), m, allergens)
		if err == nil {
			return c.Redirect("/materials", "ok", "Material "+m.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("material_form", "Material", materialData{f, id != 0})
}

func (h *handler) recipeList(c *web.Ctx) error {
	list, err := h.svc.Recipes()
	if err != nil {
		return err
	}
	q := strings.ToLower(c.Query("q"))
	list = slices.DeleteFunc(list, func(r domain.RecipeRow) bool { return !strings.Contains(strings.ToLower(r.Recipe.Label()), q) })
	items, pager := web.Paginate(c, list, 25)
	return c.Render("recipes", "Recipes", struct {
		page
		Q     string
		Rows  []domain.RecipeRow
		Pager web.Pager
	}{page{}, c.Query("q"), items, pager})
}

func (h *handler) recipe(id int64) (domain.RecipeRow, error) {
	list, err := h.svc.Recipes()
	if err != nil {
		return domain.RecipeRow{}, err
	}
	i := slices.IndexFunc(list, func(r domain.RecipeRow) bool { return r.Recipe.ID == id })
	if i < 0 {
		return domain.RecipeRow{}, store.ErrNotFound
	}
	return list[i], nil
}

type recipeLine struct {
	Material domain.Material
	Kg       float64
	Share    float64
}

func (h *handler) recipeShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	r, err := h.recipe(id)
	if err != nil {
		return err
	}
	var lines []recipeLine
	sum := 0.0
	for _, l := range r.Recipe.Lines {
		sum += l.Kg
	}
	for i, l := range r.Recipe.Lines {
		lines = append(lines, recipeLine{r.Materials[i], l.Kg, l.Kg / sum * 100})
	}
	return c.Render("recipe", r.Recipe.Label(), struct {
		page
		Recipe domain.Recipe
		Lines  []recipeLine
	}{page{}, r.Recipe, lines})
}

type recipeData struct {
	F       *web.Form
	Editing bool
}

func (h *handler) recipeForm(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	d := recipeData{F: web.NewForm(nil), Editing: id != 0}
	if id != 0 {
		r, err := h.recipe(id)
		if err != nil {
			return err
		}
		d.F = web.NewForm(map[string]string{"code": r.Recipe.Code, "name": r.Recipe.Name, "size": web.FormatFloat(r.Recipe.Size), "sequence": web.Checked(r.Recipe.Sequence), "lines": r.Text(), "active": web.Checked(r.Recipe.Active)})
	}
	return c.Render("recipe_form", "Recipe", d)
}

func (h *handler) recipeSave(c *web.Ctx) error {
	id, err := editID(c)
	if err != nil {
		return err
	}
	f := c.Form()
	r := domain.Recipe{Code: strings.ToUpper(f.Text("code", "Code", 20, true)), Name: f.Text("name", "Name", 80, true), Size: f.Float("size", "Batch size", 0.001, 1e6, true), Sequence: f.Bool("sequence"), Active: f.Bool("active")}
	r.ID = id
	lines := f.Text("lines", "Ingredients", 20000, true)
	if f.OK() {
		saved, err := h.svc.SaveRecipe(c.Actor(), r, lines)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/recipes/%d", saved), "ok", "Recipe "+r.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("recipe_form", "Recipe", recipeData{f, id != 0})
}
