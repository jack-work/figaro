package provider

type RowsMemory struct {
	spent    map[string]int
	refusals int
}

func (cfg CatchUpConfig) memory() *RowsMemory {
	if a := attemptOf(cfg.Context); a != nil {
		return a.memory
	}
	return nil
}

func (m *RowsMemory) brake(channel string, off int) {
	if m == nil {
		return
	}
	if m.spent == nil {
		m.spent = map[string]int{}
	}
	m.spent[channel] = off
}

func (m *RowsMemory) braked(channel string, off int) bool {
	if m == nil {
		return false
	}
	spent, held := m.spent[channel]
	return held && spent == off
}

func (m *RowsMemory) releaseBrake(channel string) {
	if m != nil {
		delete(m.spent, channel)
	}
}

func (m *RowsMemory) countRefusal() int {
	m.refusals++
	return m.refusals
}
