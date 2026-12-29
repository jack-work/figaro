package provider

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestALimitThatIsPassedByALittleEachRoundLeavesWhatWasSentAlone(t *testing.T) {
	changes := func(rounds int, grow func(round int) json.RawMessage, rows []json.RawMessage, send func([]json.RawMessage) []json.RawMessage) int {
		var before []json.RawMessage
		n := 0
		for r := range rounds {
			sent := send(append([]json.RawMessage(nil), rows...))
			for i := range before {
				if string(before[i]) != string(sent[i]) {
					n++
					break
				}
			}
			before = sent
			rows = append(rows, grow(r))
		}
		return n
	}

	var rows []json.RawMessage
	for i := range 40 {
		rows = append(rows, chatImageRow(t, fmt.Sprint("shot ", i), 3000))
	}
	whole, _ := BodySize(chatFrame(SliceRows(rows, nil)))
	limit := whole - 100
	bySize := changes(20, func(r int) json.RawMessage { return chatImageRow(t, fmt.Sprint("more ", r), 3000) }, rows,
		func(rows []json.RawMessage) []json.RawMessage {
			got, size, err := fit(t, rows, limit)
			if err != nil || size > limit {
				t.Fatalf("body %d over %d: %v", size, limit, err)
			}
			return got
		})
	if bySize > 4 {
		t.Errorf("20 rounds over the size limit changed what was sent before %d times", bySize)
	}

	var shots []json.RawMessage
	for i := range 81 {
		shots = append(shots, chatImageRow(t, fmt.Sprint("shot ", i), 100))
	}
	byCount := changes(20, func(r int) json.RawMessage { return chatImageRow(t, fmt.Sprint("more ", r), 100) }, shots,
		func(rows []json.RawMessage) []json.RawMessage {
			got, _ := CollectRows(FitImages(SliceRows(rows, nil), ImageLimits{MaxCount: 80, CountWhy: "80"}, ChatImages))
			if n := imagesIn(got); n > 80 {
				t.Fatalf("%d images sent, 80 allowed", n)
			}
			return got
		})
	if byCount > 2 {
		t.Errorf("20 rounds over the image count changed what was sent before %d times", byCount)
	}
}
