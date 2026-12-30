package angelus

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// Go reads the envelope's members in any case and keeps the last of two, so a
// proxy that checks the method by its exact name could pass another one. What
// params holds is judged where it is decoded, and answered there.
func TestAFrameWhoseEnvelopeNamesAMemberTwiceOrInAnotherCaseIsRefused(t *testing.T) {
	for frame, passes := range map[string]bool{
		`{"jsonrpc":"2.0","id":1,"method":"a","params":{"method":"x","Method":{"id":1}}}`:        true,
		`{"method":"a","params":{"text":"\",\"method\":\"b\""},"unknown":[{"x":1}],"Unknown":2}`: true,
		`{"method":"a","params":["method","b"]}`:                                                 true,
		`{"id":1,"result":{"a":1,"A":2}}`:                                                        true,
		`{"method":"a","method":"b"}`:                                                            false,
		`{"method":"a","Method":"b"}`:                                                            false,
		`{"METHOD":"b"}`:                                                                         false,
		`{"method":"a","\u006dethod":"b"}`:                                                       false,
		`{"method":"a","paramſ":{"figaro_id":"x"}}`:                                              false,
		`{"method":"a","params":{"deep":[{}]},"params":{}}`:                                      false,
	} {
		for _, r := range []io.Reader{strings.NewReader(`{"method":"z","params":{"a":1}}` + frame + frame), iotest.OneByteReader(strings.NewReader(frame))} {
			_, err := io.ReadAll(capFrames(rwc{r}, 1<<20))
			if passes && err != nil || !passes && !errors.Is(err, errFrameNames) {
				t.Errorf("%s: %v, passes %v", frame, err, passes)
			}
		}
		if !json.Valid([]byte(frame)) {
			t.Errorf("%s is no JSON", frame)
		}
	}
}
