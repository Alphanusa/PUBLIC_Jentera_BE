package types

type Response struct {
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
	Error   string      `json:"error,omitempty"`
	// Errors lists every invalid field of a 400 "Validation error".
	Errors []FieldError `json:"errors,omitempty"`
	Meta   interface{}  `json:"meta,omitempty"`
	// RequestID is set on 500 responses so a client can quote it when reporting the error.
	RequestID string `json:"request_id,omitempty"`
}

// FieldError is one failed validation rule: the field (as the client names it),
// the rule ("required", "email", "min", "oneof", ...), and the rule's parameter
// ("8" for min=8), if any.
type FieldError struct {
	Field string `json:"field"`
	Rule  string `json:"rule"`
	Param string `json:"param,omitempty"`
}

type PaginationQueryInterface interface {
	GetPage() int
	GetSize() int
	SetPage(page int)
	SetSize(size int)
	GetFilterDateStart() string
	GetFilterDateEnd() string
}

type PaginationQuery struct {
	Page            int    `query:"page"`
	Size            int    `query:"size"`
	FilterDateStart string `query:"filter_date_start"`
	FilterDateEnd   string `query:"filter_date_end"`
}

func (p *PaginationQuery) GetPage() int {
	return p.Page
}

func (p *PaginationQuery) GetFilterDateStart() string {
	return p.FilterDateStart
}

func (p *PaginationQuery) GetFilterDateEnd() string {
	return p.FilterDateEnd
}

func (p *PaginationQuery) GetSize() int {
	return p.Size
}

func (p *PaginationQuery) SetPage(page int) {
	p.Page = page
}

func (p *PaginationQuery) SetSize(size int) {
	p.Size = size
}

type PaginationMeta struct {
	TotalCount int `json:"total_count"`
	TotalPage  int `json:"total_page"`
	Page       int `json:"page"`
	Count      int `json:"count"`
}
