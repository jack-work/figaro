package store

func (b *XwalBackend) SetRemoveStageForTest(f func(id, stage string)) { b.removeStage = f }
