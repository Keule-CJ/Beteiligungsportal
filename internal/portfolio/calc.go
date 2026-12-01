package portfolio

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"
)

var (
	ErrInvalidInput      = errors.New("ungültige Eingabe")
	ErrInsufficientCash  = errors.New("nicht genügend Cash vorhanden")
	ErrNotFound          = errors.New("Eintrag nicht gefunden")
	ErrAlreadyCancelled  = errors.New("Eintrag bereits storniert")
)

var idSeq uint64

func newID(prefix string) string {
	n := atomic.AddUint64(&idSeq, 1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixMilli(), n)
}

func ToUSD(amount float64, currency string, fxRate float64) float64 {
	if fxRate <= 0 {
		fxRate = DefaultFXRate
	}
	if currency == "EUR" {
		return amount * fxRate
	}
	return amount
}

func FormatGermanNumber(val float64, decimals int) string {
	neg := val < 0
	abs := math.Abs(val)
	raw := fmt.Sprintf("%.*f", decimals, abs)
	parts := strings.SplitN(raw, ".", 2)
	intPart := parts[0]
	var b strings.Builder
	for i, ch := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(ch)
	}
	res := b.String()
	if len(parts) == 2 && decimals > 0 {
		res += "," + parts[1]
	}
	if neg && abs > 0 {
		return "-" + res
	}
	return res
}

func FormatNative(amount float64, currency string) string {
	sym := " $"
	if currency == "EUR" {
		sym = " €"
	}
	return FormatGermanNumber(amount, 2) + sym
}

func CalcLinearInterestNativeAsOf(p Project, asOfDateStr, fallbackStichtag string) float64 {
	if p.InterestMode == "" || p.InterestMode == "NONE" || p.InterestRate <= 0 || p.InterestStartDate == "" {
		return 0
	}
	start, err := time.Parse("2006-01-02", p.InterestStartDate)
	if err != nil {
		return 0
	}
	refStr := asOfDateStr
	if refStr == "" {
		refStr = p.LastStatusDate
	}
	if refStr == "" {
		refStr = fallbackStichtag
	}
	if refStr == "" {
		refStr = TodayISO()
	}
	end, err := time.Parse("2006-01-02", refStr)
	if err != nil || end.Before(start) {
		return 0
	}
	rate := p.InterestRate / 100.0
	if p.InterestMode == "MONTHLY" {
		monthDiff := (end.Year()-start.Year())*12 + int(end.Month()-start.Month())
		var months int
		if start.Day() == 1 {
			months = monthDiff + 1
		} else {
			extra := 0
			if end.Day() >= start.Day() {
				extra = 1
			}
			months = monthDiff + extra
			if months < 0 {
				months = 0
			}
		}
		if months < 0 {
			months = 0
		}
		return p.PrincipalNative * rate * float64(months)
	}
	days := int(end.Sub(start).Hours() / 24)
	if days < 0 {
		days = 0
	}
	return p.PrincipalNative * rate * (float64(days) / 365.0)
}

func GetProjectBaseNative(p Project) float64 {
	if p.Mode == "UNITS" {
		return p.Units * p.UnitPrice
	}
	return p.CapitalValue
}

func GetProjectTotalNative(p Project, fallbackStichtag string) float64 {
	return GetProjectBaseNative(p) + CalcLinearInterestNativeAsOf(p, p.LastStatusDate, fallbackStichtag)
}

func GetProjectTotalUSD(p Project, fxRate float64, fallbackStichtag string) float64 {
	return ToUSD(GetProjectTotalNative(p, fallbackStichtag), p.Currency, fxRate)
}

func validCurrency(c string) string {
	if c == "EUR" {
		return "EUR"
	}
	return "USD"
}

func defaultDate(d string) string {
	if strings.TrimSpace(d) == "" {
		return TodayISO()
	}
	return strings.TrimSpace(d)
}

// --- Command Payloads & Mutations ---

type FXRateReq struct {
	EurToUsd float64 `json:"eurToUsd"`
}

func ApplyFXRate(s *State, req FXRateReq) error {
	if req.EurToUsd <= 0 || math.IsNaN(req.EurToUsd) || math.IsInf(req.EurToUsd, 0) {
		return fmt.Errorf("%w: Wechselkurs muss größer als 0 sein", ErrInvalidInput)
	}
	s.Meta.EurToUsd = req.EurToUsd
	s.Meta.UnsavedChanges++
	return nil
}

type DepositReq struct {
	Target   string  `json:"target"`
	Date     string  `json:"date"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Note     string  `json:"note"`
}

func ApplyDeposit(s *State, req DepositReq) error {
	if req.Amount <= 0 || math.IsNaN(req.Amount) {
		return fmt.Errorf("%w: Betrag muss größer als 0 sein", ErrInvalidInput)
	}
	curr := validCurrency(req.Currency)
	date := defaultDate(req.Date)
	note := strings.TrimSpace(req.Note)
	usd := ToUSD(req.Amount, curr, s.Meta.EurToUsd)

	if req.Target == "NEUTRAL" {
		if note == "" {
			note = "Neutrale Einlage"
		}
		if curr == "EUR" {
			s.Cash.EUR += req.Amount
		} else {
			s.Cash.USD += req.Amount
		}
		s.NeutralDeposits = append([]NeutralDeposit{{
			ID:           newID("neu"),
			Date:         date,
			AmountNative: req.Amount,
			Currency:     curr,
			AmountUSD:    usd,
			Note:         note,
		}}, s.NeutralDeposits...)
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "NEUTRALE_EINLAGE",
			Entity:    "Gesellschaft (Neutral)",
			Detail:    fmt.Sprintf("%s (%s)", note, FormatNative(req.Amount, curr)),
			AmountUSD: usd,
			Cancelled: false,
		}}, s.Journal...)
	} else {
		idx := findShareholderIndex(s.Shareholders, req.Target)
		if idx < 0 {
			return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
		}
		if note == "" {
			note = "Privateinlage"
		}
		if curr == "EUR" {
			s.Cash.EUR += req.Amount
		} else {
			s.Cash.USD += req.Amount
		}
		s.Shareholders[idx].DepositsUSD += usd
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "EINLAGE",
			Entity:    s.Shareholders[idx].Name,
			Detail:    fmt.Sprintf("%s (%s)", note, FormatNative(req.Amount, curr)),
			AmountUSD: usd,
			Cancelled: false,
		}}, s.Journal...)
	}

	s.Meta.UnsavedChanges++
	return nil
}

type WithdrawReq struct {
	Target   string  `json:"target"`
	Date     string  `json:"date"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Note     string  `json:"note"`
}

func ApplyWithdraw(s *State, req WithdrawReq) error {
	if req.Amount <= 0 || math.IsNaN(req.Amount) {
		return fmt.Errorf("%w: Betrag muss größer als 0 sein", ErrInvalidInput)
	}
	curr := validCurrency(req.Currency)
	date := defaultDate(req.Date)
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "Privatauszahlung"
	}

	idx := findShareholderIndex(s.Shareholders, req.Target)
	if idx < 0 {
		return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
	}

	avail := s.Cash.USD
	if curr == "EUR" {
		avail = s.Cash.EUR
	}
	if avail < req.Amount-0.001 {
		return fmt.Errorf("%w: Nicht genügend Cash in %s vorhanden", ErrInsufficientCash, curr)
	}

	if curr == "EUR" {
		s.Cash.EUR -= req.Amount
		if s.Cash.EUR < 0 && s.Cash.EUR > -0.001 {
			s.Cash.EUR = 0
		}
	} else {
		s.Cash.USD -= req.Amount
		if s.Cash.USD < 0 && s.Cash.USD > -0.001 {
			s.Cash.USD = 0
		}
	}

	usd := ToUSD(req.Amount, curr, s.Meta.EurToUsd)
	s.Shareholders[idx].WithdrawalsUSD += usd
	s.Journal = append([]JournalEntry{{
		ID:        newID("j"),
		Date:      date,
		Type:      "PRIVATAUSZAHLUNG",
		Entity:    s.Shareholders[idx].Name,
		Detail:    fmt.Sprintf("%s (%s)", note, FormatNative(req.Amount, curr)),
		AmountUSD: -usd,
		Cancelled: false,
	}}, s.Journal...)

	s.Meta.UnsavedChanges++
	return nil
}

type ExpenseReq struct {
	Date     string  `json:"date"`
	Text     string  `json:"text"`
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

func ApplyExpense(s *State, req ExpenseReq) error {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return fmt.Errorf("%w: Beschreibung erforderlich", ErrInvalidInput)
	}
	if req.Amount <= 0 || math.IsNaN(req.Amount) {
		return fmt.Errorf("%w: Betrag muss größer als 0 sein", ErrInvalidInput)
	}
	curr := validCurrency(req.Currency)
	date := defaultDate(req.Date)

	avail := s.Cash.USD
	if curr == "EUR" {
		avail = s.Cash.EUR
	}
	if avail < req.Amount-0.001 {
		return fmt.Errorf("%w: Nicht genügend Cash in %s vorhanden", ErrInsufficientCash, curr)
	}

	if curr == "EUR" {
		s.Cash.EUR -= req.Amount
		if s.Cash.EUR < 0 && s.Cash.EUR > -0.001 {
			s.Cash.EUR = 0
		}
	} else {
		s.Cash.USD -= req.Amount
		if s.Cash.USD < 0 && s.Cash.USD > -0.001 {
			s.Cash.USD = 0
		}
	}

	usd := ToUSD(req.Amount, curr, s.Meta.EurToUsd)
	s.Expenses = append([]Expense{{
		ID:           newID("exp"),
		Date:         date,
		Text:         text,
		AmountNative: req.Amount,
		Currency:     curr,
		AmountUSD:    usd,
	}}, s.Expenses...)
	s.Journal = append([]JournalEntry{{
		ID:        newID("j"),
		Date:      date,
		Type:      "AUSGABE",
		Entity:    "Ausgabe",
		Detail:    fmt.Sprintf("%s (%s)", text, FormatNative(req.Amount, curr)),
		AmountUSD: -usd,
		Cancelled: false,
	}}, s.Journal...)

	s.Meta.UnsavedChanges++
	return nil
}

type CancelExpenseReq struct {
	ID string `json:"id"`
}

func ApplyCancelExpense(s *State, req CancelExpenseReq) error {
	idx := -1
	for i, e := range s.Expenses {
		if e.ID == req.ID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("%w: Ausgabe nicht gefunden", ErrNotFound)
	}

	removed := s.Expenses[idx]
	s.Expenses = append(s.Expenses[:idx], s.Expenses[idx+1:]...)

	if removed.ID != "exp-startup-2026" {
		if removed.Currency == "EUR" {
			s.Cash.EUR += removed.AmountNative
		} else {
			s.Cash.USD += removed.AmountNative
		}
	}

	for i := range s.Journal {
		j := &s.Journal[i]
		if !j.Cancelled && j.Type == "AUSGABE" && j.Date == removed.Date && math.Abs(j.AmountUSD+removed.AmountUSD) < 0.02 {
			j.Cancelled = true
			break
		}
	}

	s.StornoLog = append([]StornoEntry{{
		StornoDate:    TodayISO(),
		OrigDate:      removed.Date,
		OrigType:      "AUSGABE",
		Entity:        "Ausgabe",
		Detail:        removed.Text + " (Storniert)",
		OrigAmountUSD: removed.AmountUSD,
	}}, s.StornoLog...)

	s.Meta.UnsavedChanges++
	return nil
}

type CreateProjectReq struct {
	Name              string  `json:"name"`
	Date              string  `json:"date"`
	Category          string  `json:"category"`
	Mode              string  `json:"mode"`
	Currency          string  `json:"currency"`
	Horizon           string  `json:"horizon"`
	Risk              int     `json:"risk"`
	Units             float64 `json:"units"`
	UnitPrice         float64 `json:"unitPrice"`
	CapitalValue      float64 `json:"capitalValue"`
	Source            string  `json:"source"`
	ShareholderID     string  `json:"shareholderId"`
	FeeType           string  `json:"feeType"`
	FeeVal            float64 `json:"feeVal"`
	InterestMode      string  `json:"interestMode"`
	InterestRate      float64 `json:"interestRate"`
	InterestStartDate string  `json:"interestStartDate"`
	Note              string  `json:"note"`
}

func ApplyCreateProject(s *State, req CreateProjectReq) error {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return fmt.Errorf("%w: Projektname erforderlich", ErrInvalidInput)
	}
	date := defaultDate(req.Date)
	curr := validCurrency(req.Currency)
	mode := "CAPITAL"
	if req.Mode == "UNITS" {
		mode = "UNITS"
	}
	cat := strings.TrimSpace(req.Category)
	if cat == "" {
		cat = "Beteiligungen"
	}
	horizon := strings.TrimSpace(req.Horizon)
	if horizon == "" {
		horizon = "Langfristig"
	}
	risk := req.Risk
	if risk < 1 || risk > 5 {
		risk = 3
	}
	note := strings.TrimSpace(req.Note)

	var netNat float64
	if mode == "UNITS" {
		if req.Units < 0 || req.UnitPrice < 0 {
			return fmt.Errorf("%w: Einheiten und Kurs müssen >= 0 sein", ErrInvalidInput)
		}
		netNat = req.Units * req.UnitPrice
	} else {
		if req.CapitalValue < 0 {
			return fmt.Errorf("%w: Pauschalwert muss >= 0 sein", ErrInvalidInput)
		}
		netNat = req.CapitalValue
	}
	netUSD := ToUSD(netNat, curr, s.Meta.EurToUsd)

	var feeNat float64
	if req.Source == "CASH" {
		switch req.FeeType {
		case "FIXED":
			feeNat = math.Max(0, req.FeeVal)
		case "PCT":
			feeNat = netNat * (math.Max(0, req.FeeVal) / 100.0)
		}
	}
	feeUSD := ToUSD(feeNat, curr, s.Meta.EurToUsd)

	if req.Source == "CASH" {
		avail := s.Cash.USD
		if curr == "EUR" {
			avail = s.Cash.EUR
		}
		if avail < netNat+feeNat-0.001 {
			return fmt.Errorf("%w: Nicht genügend Cash in %s vorhanden", ErrInsufficientCash, curr)
		}
		if curr == "EUR" {
			s.Cash.EUR -= (netNat + feeNat)
			if s.Cash.EUR < 0 && s.Cash.EUR > -0.001 {
				s.Cash.EUR = 0
			}
		} else {
			s.Cash.USD -= (netNat + feeNat)
			if s.Cash.USD < 0 && s.Cash.USD > -0.001 {
				s.Cash.USD = 0
			}
		}

		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "NACHKAUF_CASH",
			Entity:    name,
			Detail:    fmt.Sprintf("Kauf aus Cash (%s)", FormatNative(netNat, curr)),
			AmountUSD: -netUSD,
			Cancelled: false,
		}}, s.Journal...)

		if feeUSD > 0 {
			s.Journal = append([]JournalEntry{{
				ID:        newID("jf"),
				Date:      date,
				Type:      "GEBUEHR",
				Entity:    name,
				Detail:    fmt.Sprintf("Einzahlungsgebühr (%s)", FormatNative(feeNat, curr)),
				AmountUSD: -feeUSD,
				Cancelled: false,
			}}, s.Journal...)
		}
	} else {
		idx := findShareholderIndex(s.Shareholders, req.ShareholderID)
		if idx < 0 {
			return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
		}
		s.Shareholders[idx].DepositsUSD += netUSD
		shName := s.Shareholders[idx].Name
		s.Contributions = append([]Contribution{{
			ID:        newID("c"),
			Date:      date,
			SH:        req.ShareholderID,
			Project:   name,
			Detail:    fmt.Sprintf("Direkte Projekteinbringung (%s)", FormatNative(netNat, curr)),
			AmountUSD: netUSD,
		}}, s.Contributions...)
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "PROJEKTEINBRINGUNG",
			Entity:    fmt.Sprintf("%s (%s)", name, shName),
			Detail:    fmt.Sprintf("Direkte Projekteinbringung durch %s (%s)", shName, FormatNative(netNat, curr)),
			AmountUSD: netUSD,
			Cancelled: false,
		}}, s.Journal...)
	}

	intMode := "NONE"
	if req.InterestMode == "MONTHLY" || req.InterestMode == "ANNUAL" {
		intMode = req.InterestMode
	}
	intRate := 0.0
	intStart := ""
	if intMode != "NONE" {
		intRate = math.Max(0, req.InterestRate)
		intStart = req.InterestStartDate
	}

	histType := "NACHKAUF_CASH"
	if req.Source != "CASH" {
		histType = "PROJEKTEINBRINGUNG"
	}
	histDetail := note
	if histDetail == "" {
		histDetail = "Erstanlage"
	}

	proj := Project{
		ID:                newID("p"),
		Name:              name,
		Category:          cat,
		Horizon:           horizon,
		Risk:              risk,
		Mode:              mode,
		Currency:          curr,
		Units:             0,
		UnitPrice:         0,
		CapitalValue:      0,
		CostBasisUSD:      netUSD + feeUSD,
		InterestMode:      intMode,
		InterestRate:      intRate,
		InterestStartDate: intStart,
		PrincipalNative:   netNat,
		LastStatusDate:    date,
		LastCheckedDate:   date,
		Note:              note,
		History: []ProjectHistory{{
			ID:        newID("h"),
			Date:      date,
			Type:      histType,
			Detail:    histDetail,
			ValueUSD:  netUSD,
			Cancelled: false,
		}},
	}
	if mode == "UNITS" {
		proj.Units = req.Units
		proj.UnitPrice = req.UnitPrice
	} else {
		proj.CapitalValue = req.CapitalValue
	}

	s.Projects = append(s.Projects, proj)
	s.Meta.UnsavedChanges++
	return nil
}

type ProjectActionReq struct {
	ProjectID         string  `json:"projectId"`
	Type              string  `json:"type"`
	Date              string  `json:"date"`
	Note              string  `json:"note"`
	Name              string  `json:"name"`
	Category          string  `json:"category"`
	Horizon           string  `json:"horizon"`
	Risk              int     `json:"risk"`
	Units             float64 `json:"units"`
	UnitPrice         float64 `json:"unitPrice"`
	CapitalValue      float64 `json:"capitalValue"`
	ShareholderID     string  `json:"shareholderId"`
	AddUnits          float64 `json:"addUnits"`
	AddUnitPrice      float64 `json:"addUnitPrice"`
	AddAmount         float64 `json:"addAmount"`
	PayoutAmount      float64 `json:"payoutAmount"`
	PayoutCurrency    string  `json:"payoutCurrency"`
	TopUpNet          float64 `json:"topUpNet"`
	TopUpFee          float64 `json:"topUpFee"`
	InterestMode      string  `json:"interestMode"`
	InterestRate      float64 `json:"interestRate"`
	InterestStartDate string  `json:"interestStartDate"`
}

func ApplyProjectAction(s *State, req ProjectActionReq) error {
	pIdx := -1
	for i := range s.Projects {
		if s.Projects[i].ID == req.ProjectID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return fmt.Errorf("%w: Projekt nicht gefunden", ErrNotFound)
	}
	p := &s.Projects[pIdx]
	date := defaultDate(req.Date)
	note := strings.TrimSpace(req.Note)

	switch req.Type {
	case "REVALUE", "CORRECTION":
		if p.Mode == "UNITS" {
			if req.Units < 0 || req.UnitPrice < 0 {
				return fmt.Errorf("%w: Einheiten und Kurs müssen >= 0 sein", ErrInvalidInput)
			}
			p.Units = req.Units
			p.UnitPrice = req.UnitPrice
		} else {
			if req.CapitalValue < 0 {
				return fmt.Errorf("%w: Pauschalwert muss >= 0 sein", ErrInvalidInput)
			}
			p.CapitalValue = req.CapitalValue
		}
		p.LastStatusDate = date
		p.LastCheckedDate = date
		nextUSD := GetProjectTotalUSD(*p, s.Meta.EurToUsd, s.Meta.Stichtag)
		if req.Type == "CORRECTION" {
			p.CostBasisUSD = nextUSD
			p.PrincipalNative = GetProjectBaseNative(*p)
		}
		detailTxt := note
		if detailTxt == "" {
			detailTxt = "Stand aktualisiert"
		}
		jType := "NEUBEWERTUNG"
		if req.Type == "CORRECTION" {
			jType = "KORREKTUR"
		}
		p.History = append(p.History, ProjectHistory{
			ID:        newID("h"),
			Date:      date,
			Type:      jType,
			Detail:    detailTxt,
			ValueUSD:  nextUSD,
			Cancelled: false,
		})
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      jType,
			Entity:    p.Name,
			Detail:    detailTxt,
			AmountUSD: nextUSD,
			Cancelled: false,
		}}, s.Journal...)

	case "SHAREHOLDER_CONTRIB":
		shIdx := findShareholderIndex(s.Shareholders, req.ShareholderID)
		if shIdx < 0 {
			return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
		}
		var addNat float64
		var detailDesc string
		if p.Mode == "UNITS" {
			if req.AddUnits <= 0 || req.AddUnitPrice <= 0 {
				return fmt.Errorf("%w: Einheiten und Kurs müssen > 0 sein", ErrInvalidInput)
			}
			addNat = req.AddUnits * req.AddUnitPrice
			p.Units += req.AddUnits
			p.UnitPrice = req.AddUnitPrice
			detailDesc = fmt.Sprintf("+%s Einheiten à %s (%s)", FormatGermanNumber(req.AddUnits, 4), FormatNative(req.AddUnitPrice, p.Currency), FormatNative(addNat, p.Currency))
		} else {
			if req.AddAmount <= 0 {
				return fmt.Errorf("%w: Einbringungsbetrag muss > 0 sein", ErrInvalidInput)
			}
			addNat = req.AddAmount
			p.CapitalValue += addNat
			detailDesc = fmt.Sprintf("+%s Pauschal-Einbringung", FormatNative(addNat, p.Currency))
		}
		addUSD := ToUSD(addNat, p.Currency, s.Meta.EurToUsd)
		p.PrincipalNative += addNat
		p.CostBasisUSD += addUSD
		p.LastStatusDate = date
		p.LastCheckedDate = date
		s.Shareholders[shIdx].DepositsUSD += addUSD

		nextUSD := GetProjectTotalUSD(*p, s.Meta.EurToUsd, s.Meta.Stichtag)
		shName := s.Shareholders[shIdx].Name
		fullDetail := fmt.Sprintf("Direkte Einbringung durch %s: %s", shName, detailDesc)
		if note != "" {
			fullDetail += " (" + note + ")"
		}
		contribDetail := detailDesc
		if note != "" {
			contribDetail = note + " · " + detailDesc
		}
		s.Contributions = append([]Contribution{{
			ID:        newID("c"),
			Date:      date,
			SH:        req.ShareholderID,
			Project:   p.Name,
			Detail:    contribDetail,
			AmountUSD: addUSD,
		}}, s.Contributions...)
		p.History = append(p.History, ProjectHistory{
			ID:        newID("h"),
			Date:      date,
			Type:      "PROJEKTEINBRINGUNG",
			Detail:    fullDetail,
			ValueUSD:  nextUSD,
			Cancelled: false,
		})
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "PROJEKTEINBRINGUNG",
			Entity:    fmt.Sprintf("%s (%s)", p.Name, shName),
			Detail:    fullDetail,
			AmountUSD: addUSD,
			Cancelled: false,
		}}, s.Journal...)

	case "PAYOUT_PROFIT", "PAYOUT_CAPITAL":
		if req.PayoutAmount <= 0 {
			return fmt.Errorf("%w: Ausschüttungsbetrag muss > 0 sein", ErrInvalidInput)
		}
		curr := validCurrency(req.PayoutCurrency)
		if curr == "EUR" {
			s.Cash.EUR += req.PayoutAmount
		} else {
			s.Cash.USD += req.PayoutAmount
		}
		p.LastCheckedDate = date
		jType := "AUSSCHÜTTUNG_CASH"
		if req.Type == "PAYOUT_CAPITAL" {
			jType = "KAPITALRÜCKFÜHRUNG"
		}
		dTxt := note
		if dTxt == "" {
			dTxt = "Ausschüttung ins Cash"
		}
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      jType,
			Entity:    p.Name,
			Detail:    fmt.Sprintf("%s (%s)", dTxt, FormatNative(req.PayoutAmount, curr)),
			AmountUSD: ToUSD(req.PayoutAmount, curr, s.Meta.EurToUsd),
			Cancelled: false,
		}}, s.Journal...)

	case "TOP_UP_BUY":
		if req.TopUpNet <= 0 || req.TopUpFee < 0 {
			return fmt.Errorf("%w: Nachkaufbetrag muss > 0 sein", ErrInvalidInput)
		}
		avail := s.Cash.USD
		if p.Currency == "EUR" {
			avail = s.Cash.EUR
		}
		if avail < req.TopUpNet+req.TopUpFee-0.001 {
			return fmt.Errorf("%w: Nicht genügend Cash in %s vorhanden", ErrInsufficientCash, p.Currency)
		}
		if p.Currency == "EUR" {
			s.Cash.EUR -= (req.TopUpNet + req.TopUpFee)
			if s.Cash.EUR < 0 && s.Cash.EUR > -0.001 {
				s.Cash.EUR = 0
			}
		} else {
			s.Cash.USD -= (req.TopUpNet + req.TopUpFee)
			if s.Cash.USD < 0 && s.Cash.USD > -0.001 {
				s.Cash.USD = 0
			}
		}
		if p.Mode == "UNITS" && p.UnitPrice > 0 {
			p.Units += req.TopUpNet / p.UnitPrice
		} else {
			p.CapitalValue += req.TopUpNet
		}
		p.PrincipalNative += req.TopUpNet
		p.CostBasisUSD += ToUSD(req.TopUpNet+req.TopUpFee, p.Currency, s.Meta.EurToUsd)
		p.LastStatusDate = date
		p.LastCheckedDate = date
		nextUSD := GetProjectTotalUSD(*p, s.Meta.EurToUsd, s.Meta.Stichtag)
		topDetail := "Nachkauf " + FormatNative(req.TopUpNet, p.Currency)
		p.History = append(p.History, ProjectHistory{
			ID:        newID("h"),
			Date:      date,
			Type:      "NACHKAUF_CASH",
			Detail:    topDetail,
			ValueUSD:  nextUSD,
			Cancelled: false,
		})
		s.Journal = append([]JournalEntry{{
			ID:        newID("j"),
			Date:      date,
			Type:      "NACHKAUF_CASH",
			Entity:    p.Name,
			Detail:    topDetail,
			AmountUSD: -ToUSD(req.TopUpNet, p.Currency, s.Meta.EurToUsd),
			Cancelled: false,
		}}, s.Journal...)
		if req.TopUpFee > 0 {
			s.Journal = append([]JournalEntry{{
				ID:        newID("jf"),
				Date:      date,
				Type:      "GEBUEHR",
				Entity:    p.Name,
				Detail:    fmt.Sprintf("Einzahlungsgebühr (%s)", FormatNative(req.TopUpFee, p.Currency)),
				AmountUSD: -ToUSD(req.TopUpFee, p.Currency, s.Meta.EurToUsd),
				Cancelled: false,
			}}, s.Journal...)
		}

	case "EDIT_META":
		if n := strings.TrimSpace(req.Name); n != "" {
			p.Name = n
		}
		if c := strings.TrimSpace(req.Category); c != "" {
			p.Category = c
		}
		if h := strings.TrimSpace(req.Horizon); h != "" {
			p.Horizon = h
		}
		if req.Risk >= 1 && req.Risk <= 5 {
			p.Risk = req.Risk
		}
		intMode := "NONE"
		if req.InterestMode == "MONTHLY" || req.InterestMode == "ANNUAL" {
			intMode = req.InterestMode
		}
		p.InterestMode = intMode
		if intMode == "NONE" {
			p.InterestRate = 0
			p.InterestStartDate = ""
		} else {
			p.InterestRate = math.Max(0, req.InterestRate)
			p.InterestStartDate = req.InterestStartDate
		}
		p.LastCheckedDate = date
		if note != "" {
			p.Note = note
		}

	default:
		return fmt.Errorf("%w: Unbekannte Projektaktion", ErrInvalidInput)
	}

	s.Meta.UnsavedChanges++
	return nil
}

type CreateShareholderReq struct {
	Name string `json:"name"`
}

func ApplyCreateShareholder(s *State, req CreateShareholderReq) error {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return fmt.Errorf("%w: Shareholder-Name erforderlich", ErrInvalidInput)
	}
	for _, existing := range s.Shareholders {
		if strings.EqualFold(existing.Name, name) || strings.EqualFold(existing.ID, name) {
			return fmt.Errorf("%w: Shareholder existiert bereits", ErrInvalidInput)
		}
	}
	s.Shareholders = append(s.Shareholders, Shareholder{
		ID:             newID("sh"),
		Name:           name,
		DepositsUSD:    0,
		WithdrawalsUSD: 0,
	})
	s.Meta.UnsavedChanges++
	return nil
}

type UpdateShareholderReq struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func ApplyUpdateShareholder(s *State, req UpdateShareholderReq) error {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return fmt.Errorf("%w: Shareholder-Name erforderlich", ErrInvalidInput)
	}
	idx := findShareholderIndex(s.Shareholders, req.ID)
	if idx < 0 {
		return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
	}
	for i, existing := range s.Shareholders {
		if i != idx && strings.EqualFold(existing.Name, name) {
			return fmt.Errorf("%w: Ein anderer Shareholder trägt bereits diesen Namen", ErrInvalidInput)
		}
	}
	s.Shareholders[idx].Name = name
	s.Meta.UnsavedChanges++
	return nil
}

type DeleteShareholderReq struct {
	ID string `json:"id"`
}

func ApplyDeleteShareholder(s *State, req DeleteShareholderReq) error {
	idx := findShareholderIndex(s.Shareholders, req.ID)
	if idx < 0 {
		return fmt.Errorf("%w: Shareholder nicht gefunden", ErrNotFound)
	}
	removed := s.Shareholders[idx]
	s.Shareholders = append(s.Shareholders[:idx], s.Shareholders[idx+1:]...)
	if removed.DepositsUSD > 0 || removed.WithdrawalsUSD > 0 {
		s.StornoLog = append([]StornoEntry{{
			StornoDate:    TodayISO(),
			OrigDate:      s.Meta.Stichtag,
			OrigType:      "SHAREHOLDER_ENTFERNT",
			Entity:        removed.Name,
			Detail:        fmt.Sprintf("Shareholder entfernt (Einlagen %s / Auszahlungen %s)", FormatNative(removed.DepositsUSD, "USD"), FormatNative(removed.WithdrawalsUSD, "USD")),
			OrigAmountUSD: removed.DepositsUSD - removed.WithdrawalsUSD,
		}}, s.StornoLog...)
	}
	s.Meta.UnsavedChanges++
	return nil
}

type DeleteProjectReq struct {
	ProjectID string `json:"projectId"`
}

func ApplyDeleteProject(s *State, req DeleteProjectReq) error {
	idx := -1
	for i := range s.Projects {
		if s.Projects[i].ID == req.ProjectID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("%w: Projekt nicht gefunden", ErrNotFound)
	}
	removed := s.Projects[idx]
	valUSD := GetProjectTotalUSD(removed, s.Meta.EurToUsd, s.Meta.Stichtag)
	s.Projects = append(s.Projects[:idx], s.Projects[idx+1:]...)
	s.StornoLog = append([]StornoEntry{{
		StornoDate:    TodayISO(),
		OrigDate:      removed.LastStatusDate,
		OrigType:      "PROJEKT_ENTFERNT",
		Entity:        removed.Name,
		Detail:        "Projekt entfernt",
		OrigAmountUSD: valUSD,
	}}, s.StornoLog...)
	s.Meta.UnsavedChanges++
	return nil
}

type CancelProjectHistoryReq struct {
	ProjectID string `json:"projectId"`
	HistoryID string `json:"historyId"`
}

func ApplyCancelProjectHistory(s *State, req CancelProjectHistoryReq) error {
	pIdx := -1
	for i := range s.Projects {
		if s.Projects[i].ID == req.ProjectID {
			pIdx = i
			break
		}
	}
	if pIdx < 0 {
		return fmt.Errorf("%w: Projekt nicht gefunden", ErrNotFound)
	}
	p := &s.Projects[pIdx]
	hIdx := -1
	for i := range p.History {
		if p.History[i].ID == req.HistoryID {
			hIdx = i
			break
		}
	}
	if hIdx < 0 {
		return fmt.Errorf("%w: Historien-Eintrag nicht gefunden", ErrNotFound)
	}
	if p.History[hIdx].Cancelled {
		return ErrAlreadyCancelled
	}

	p.History[hIdx].Cancelled = true
	hItem := p.History[hIdx]

	for i := range s.Journal {
		j := &s.Journal[i]
		if !j.Cancelled && strings.HasPrefix(j.Entity, p.Name) && j.Date == hItem.Date && j.Detail == hItem.Detail {
			j.Cancelled = true
			break
		}
	}

	s.StornoLog = append([]StornoEntry{{
		StornoDate:    TodayISO(),
		OrigDate:      hItem.Date,
		OrigType:      hItem.Type,
		Entity:        p.Name,
		Detail:        hItem.Detail + " (Storniert)",
		OrigAmountUSD: hItem.ValueUSD,
	}}, s.StornoLog...)

	s.Meta.UnsavedChanges++
	return nil
}

type ChecklistReq struct {
	Date       string   `json:"date"`
	ProjectIDs []string `json:"projectIds"`
}

func ApplyChecklist(s *State, req ChecklistReq) error {
	date := defaultDate(req.Date)
	set := make(map[string]struct{}, len(req.ProjectIDs))
	for _, id := range req.ProjectIDs {
		set[id] = struct{}{}
	}
	for i := range s.Projects {
		if _, ok := set[s.Projects[i].ID]; ok {
			s.Projects[i].LastCheckedDate = date
		}
	}
	s.Meta.UnsavedChanges++
	return nil
}

func findShareholderIndex(list []Shareholder, id string) int {
	for i, sh := range list {
		if sh.ID == id {
			return i
		}
	}
	return -1
}
