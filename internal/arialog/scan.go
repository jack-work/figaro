package arialog

type rangeScanner[T any] interface {
	ScanRange(from, to uint64, yield func(Entry[T]) bool)
}

func Scan[T any](log Log[T], from, to uint64, yield func(Entry[T]) bool) {
	if log == nil {
		return
	}
	if s, ok := log.(rangeScanner[T]); ok {
		s.ScanRange(from, to, yield)
		return
	}
	for _, e := range log.Read() {
		k := e.LT
		if k <= from || (to > 0 && k > to) {
			continue
		}
		if !yield(e) {
			return
		}
	}
}

func ScanAll[T any](log Log[T], yield func(Entry[T]) bool) { Scan(log, 0, 0, yield) }

type Extent[T any] struct {
	Rows      int
	Tail      Entry[T]
	TailReads bool
	Meets     bool
}

type extentLog[T any] interface {
	Extent() (Extent[T], error)
}

func ExtentOf[T any](log Log[T]) (Extent[T], error) {
	if e, ok := log.(extentLog[T]); ok {
		return e.Extent()
	}
	e := Extent[T]{Rows: log.Len(), Meets: true}
	e.Tail, e.TailReads = log.PeekTail()
	return e, nil
}

type ownRowsHider interface{ HidesOwnRows() bool }

func ViewHidesOwnRows[T any](log Log[T]) bool {
	h, ok := log.(ownRowsHider)
	return ok && h.HidesOwnRows()
}

type asideLog[T any] interface {
	Aside() ([]Entry[T], error)
}

func AsideOf[T any](log Log[T]) ([]Entry[T], error) {
	if a, ok := log.(asideLog[T]); ok {
		return a.Aside()
	}
	return nil, nil
}
