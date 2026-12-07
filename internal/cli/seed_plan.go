package cli

type seedPlan struct {
	kind seedKind
	from int
}

type seedKind int

const (
	seedWindow seedKind = iota
	seedTail
	seedSuffix
	seedNothing
)
