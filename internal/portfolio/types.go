package portfolio

import (
	"fmt"
	"strings"
	"time"
)

const DefaultFXRate = 1.087955

// State represents the complete shared portfolio state persisted on the server.
// Secrets such as admin credentials are never stored in or serialized from State.
type State struct {
	Meta            Meta             `json:"meta"`
	Cash            Cash             `json:"cash"`
	Shareholders    []Shareholder    `json:"shareholders"`
	Contributions   []Contribution   `json:"contributions"`
	NeutralDeposits []NeutralDeposit `json:"neutralDeposits"`
	Projects        []Project        `json:"projects"`
	Expenses        []Expense        `json:"expenses"`
	Journal         []JournalEntry   `json:"journal"`
	StornoLog       []StornoEntry    `json:"stornoLog"`
}

type Meta struct {
	CompanyName     string  `json:"companyName"`
	IsDemo          bool    `json:"isDemo"`
	Stichtag        string  `json:"stichtag"`
	EurToUsd        float64 `json:"eurToUsd"`
	EurUsdRate      float64 `json:"eurUsdRate,omitempty"`
	UnsavedChanges  int     `json:"unsavedChanges"`
	HasImportedData bool    `json:"hasImportedData"`
}

type Cash struct {
	USD float64 `json:"usd"`
	EUR float64 `json:"eur"`
}

type Shareholder struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	DepositsUSD    float64 `json:"depositsUSD"`
	WithdrawalsUSD float64 `json:"withdrawalsUSD"`
}

type Contribution struct {
	ID        string  `json:"id"`
	Date      string  `json:"date"`
	SH        string  `json:"sh"`
	Project   string  `json:"project"`
	Detail    string  `json:"detail"`
	AmountUSD float64 `json:"amountUSD"`
}

type NeutralDeposit struct {
	ID           string  `json:"id"`
	Date         string  `json:"date"`
	AmountNative float64 `json:"amountNative"`
	Currency     string  `json:"currency"`
	AmountUSD    float64 `json:"amountUSD"`
	Note         string  `json:"note"`
}

type Project struct {
	ID                string           `json:"id"`
	Name              string           `json:"name"`
	Category          string           `json:"category"`
	Horizon           string           `json:"horizon"`
	Risk              int              `json:"risk"`
	Mode              string           `json:"mode"`
	Currency          string           `json:"currency"`
	Units             float64          `json:"units"`
	UnitPrice         float64          `json:"unitPrice"`
	CapitalValue      float64          `json:"capitalValue"`
	CostBasisUSD      float64          `json:"costBasisUSD"`
	InterestMode      string           `json:"interestMode"`
	InterestRate      float64          `json:"interestRate"`
	InterestStartDate string           `json:"interestStartDate"`
	PrincipalNative   float64          `json:"principalNative"`
	LastStatusDate    string           `json:"lastStatusDate"`
	LastCheckedDate   string           `json:"lastCheckedDate"`
	Note              string           `json:"note"`
	History           []ProjectHistory `json:"history"`
}

type ProjectHistory struct {
	ID        string  `json:"id"`
	Date      string  `json:"date"`
	Type      string  `json:"type"`
	Detail    string  `json:"detail"`
	ValueUSD  float64 `json:"valueUSD"`
	Cancelled bool    `json:"cancelled"`
}

type Expense struct {
	ID           string  `json:"id"`
	Date         string  `json:"date"`
	Text         string  `json:"text"`
	AmountNative float64 `json:"amountNative"`
	Currency     string  `json:"currency"`
	AmountUSD    float64 `json:"amountUSD"`
}

type JournalEntry struct {
	ID        string  `json:"id"`
	Date      string  `json:"date"`
	Type      string  `json:"type"`
	Entity    string  `json:"entity"`
	Detail    string  `json:"detail"`
	AmountUSD float64 `json:"amountUSD"`
	Cancelled bool    `json:"cancelled"`
}

type StornoEntry struct {
	StornoDate    string  `json:"stornoDate"`
	OrigDate      string  `json:"origDate"`
	OrigType      string  `json:"origType"`
	Entity        string  `json:"entity"`
	Detail        string  `json:"detail"`
	OrigAmountUSD float64 `json:"origAmountUSD"`
}

// TodayISO returns the current UTC date formatted as YYYY-MM-DD.
func TodayISO() string {
	return time.Now().UTC().Format("2006-01-02")
}

// NewCleanState returns a completely empty initial portfolio state with zero demo or personal data.
func NewCleanState() State {
	return State{
		Meta: Meta{
			CompanyName:     "Welldone LLC",
			IsDemo:          false,
			Stichtag:        TodayISO(),
			EurToUsd:        DefaultFXRate,
			UnsavedChanges:  0,
			HasImportedData: false,
		},
		Cash: Cash{
			USD: 0,
			EUR: 0,
		},
		Shareholders:    []Shareholder{},
		Contributions:   []Contribution{},
		NeutralDeposits: []NeutralDeposit{},
		Projects:        []Project{},
		Expenses:        []Expense{},
		Journal:         []JournalEntry{},
		StornoLog:       []StornoEntry{},
	}
}

// NormalizeState ensures all slices are non-nil, defaults are valid, and secrets are stripped.
func NormalizeState(in State, markImported bool) State {
	base := NewCleanState()

	out := in
	if strings.TrimSpace(out.Meta.CompanyName) == "" {
		out.Meta.CompanyName = base.Meta.CompanyName
	}
	out.Meta.IsDemo = false
	if out.Meta.EurToUsd <= 0 && out.Meta.EurUsdRate > 0 {
		out.Meta.EurToUsd = out.Meta.EurUsdRate
	}
	if out.Meta.EurToUsd <= 0 {
		out.Meta.EurToUsd = DefaultFXRate
	}
	out.Meta.EurUsdRate = 0 // canonicalize on eurToUsd
	if strings.TrimSpace(out.Meta.Stichtag) == "" {
		out.Meta.Stichtag = base.Meta.Stichtag
	}
	if markImported {
		out.Meta.HasImportedData = true
		out.Meta.UnsavedChanges = 0
	}

	if out.Shareholders == nil {
		out.Shareholders = []Shareholder{}
	} else {
		for i := range out.Shareholders {
			if strings.TrimSpace(out.Shareholders[i].ID) == "" {
				if strings.TrimSpace(out.Shareholders[i].Name) != "" {
					out.Shareholders[i].ID = out.Shareholders[i].Name
				} else {
					out.Shareholders[i].ID = fmt.Sprintf("SH-%d", i+1)
				}
			}
			if strings.TrimSpace(out.Shareholders[i].Name) == "" {
				out.Shareholders[i].Name = out.Shareholders[i].ID
			}
		}
	}

	if out.Contributions == nil {
		out.Contributions = []Contribution{}
	}
	for i := range out.Contributions {
		if out.Contributions[i].ID == "" {
			out.Contributions[i].ID = fmt.Sprintf("c-imp-%d", i)
		}
		if out.Contributions[i].Date == "" {
			out.Contributions[i].Date = out.Meta.Stichtag
		}
		if out.Contributions[i].Project == "" {
			out.Contributions[i].Project = "Projekt"
		}
		if out.Contributions[i].Detail == "" {
			out.Contributions[i].Detail = "Direkte Projekteinbringung"
		}
	}

	if out.NeutralDeposits == nil {
		out.NeutralDeposits = []NeutralDeposit{}
	}

	if out.Projects == nil {
		out.Projects = []Project{}
	}
	for i := range out.Projects {
		p := &out.Projects[i]
		if p.ID == "" {
			p.ID = fmt.Sprintf("p-imp-%d", i)
		}
		if p.Name == "" {
			p.Name = fmt.Sprintf("Projekt %d", i+1)
		}
		if p.Category == "" {
			p.Category = "Beteiligungen"
		}
		if p.Horizon == "" {
			p.Horizon = "Langfristig"
		}
		if p.Risk <= 0 {
			p.Risk = 3
		}
		if p.Mode != "UNITS" {
			p.Mode = "CAPITAL"
		}
		if p.Currency != "EUR" {
			p.Currency = "USD"
		}
		if p.InterestMode != "MONTHLY" && p.InterestMode != "ANNUAL" {
			p.InterestMode = "NONE"
		}
		if p.LastStatusDate == "" {
			p.LastStatusDate = out.Meta.Stichtag
		}
		if p.LastCheckedDate == "" {
			p.LastCheckedDate = p.LastStatusDate
		}
		if p.History == nil {
			p.History = []ProjectHistory{}
		}
		for hi := range p.History {
			if p.History[hi].ID == "" {
				p.History[hi].ID = fmt.Sprintf("h-imp-%d-%d", i, hi)
			}
			if p.History[hi].Date == "" {
				p.History[hi].Date = p.LastStatusDate
			}
			if p.History[hi].Type == "" {
				p.History[hi].Type = "NEUBEWERTUNG"
			}
		}
	}

	if out.Expenses == nil {
		out.Expenses = []Expense{}
	}
	for i := range out.Expenses {
		e := &out.Expenses[i]
		if e.ID == "" {
			e.ID = fmt.Sprintf("exp-imp-%d", i)
		}
		if e.Date == "" {
			e.Date = out.Meta.Stichtag
		}
		if e.Text == "" {
			e.Text = "Ausgabe"
		}
		if e.Currency != "EUR" {
			e.Currency = "USD"
		}
		if e.AmountNative == 0 && e.AmountUSD != 0 {
			e.AmountNative = e.AmountUSD
		}
	}

	if out.Journal == nil {
		out.Journal = []JournalEntry{}
	}
	for i := range out.Journal {
		j := &out.Journal[i]
		if j.ID == "" {
			j.ID = fmt.Sprintf("j-imp-%d", i)
		}
		if j.Date == "" {
			j.Date = out.Meta.Stichtag
		}
		if j.Type == "" {
			j.Type = "NEUBEWERTUNG"
		}
	}

	if out.StornoLog == nil {
		out.StornoLog = []StornoEntry{}
	}

	return out
}
