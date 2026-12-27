package v1

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"testing"
	"testing/quick"
)

func FuzzDecodeStrictInteractionRequest(f *testing.F) {
	valid, err := json.Marshal(validRequest())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"protocol_version":"v1","model":"x","input":[`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var request InteractionRequest
		_ = decodeStrict(data, &request)
	})
}

func FuzzBlobRefValidate(f *testing.F) {
	f.Add([]byte("hello"), "text/plain", int64(5))
	f.Add([]byte{}, "application/octet-stream", int64(0))
	f.Fuzz(func(t *testing.T, data []byte, mediaType string, claimedSize int64) {
		blob := BlobRef{
			Source: BlobSourceInline, Data: base64.StdEncoding.EncodeToString(data),
			MediaType: mediaType, SizeBytes: &claimedSize,
		}
		_ = blob.Validate()
	})
}

func FuzzReducerFragmentsNeverPanic(f *testing.F) {
	f.Add("hello", uint16(2), uint16(4))
	f.Add(`{"x":"世界"}`, uint16(1), uint16(5))
	f.Fuzz(func(t *testing.T, text string, firstRaw, secondRaw uint16) {
		if len(text) > 4096 {
			t.Skip()
		}
		first := int(firstRaw) % (len(text) + 1)
		second := int(secondRaw) % (len(text) + 1)
		if first > second {
			first, second = second, first
		}
		reducer := NewReducer()
		for _, event := range textInteractionEventsFromFragments(text[:first], text[first:second], text[second:]) {
			if err := reducer.Apply(event); err != nil {
				return
			}
		}
		_, _ = reducer.Result()
	})
}

func FuzzEventValidationAndReductionNeverPanic(f *testing.F) {
	f.Add(uint64(0), "interaction.created", "int_1", "evt_1")
	f.Add(uint64(9), "unknown", "", "")
	f.Fuzz(func(t *testing.T, sequence uint64, kind, interactionID, eventID string) {
		event := Event{
			ProtocolVersion: Version, Sequence: sequence, Type: EventType(kind),
			InteractionID: interactionID, ID: eventID, Timestamp: testEventTime(),
			State: &InteractionState{Status: InteractionStatusCreated, RequestedModel: "model", ResolvedProvider: "provider", ResolvedModel: "provider/model", CreatedAt: testEventTime()},
		}
		_ = event.Validate()
		_ = NewReducer().Apply(event)
	})
}

func TestDecimalAdditionProperty(t *testing.T) {
	t.Parallel()

	property := func(leftWhole uint32, leftFraction uint16, rightWhole uint32, rightFraction uint16) bool {
		left := fmt.Sprintf("%d.%04d", leftWhole, leftFraction%10000)
		right := fmt.Sprintf("%d.%04d", rightWhole, rightFraction%10000)
		result, err := addDecimal(left, right)
		if err != nil {
			return false
		}
		leftRat, ok := new(big.Rat).SetString(left)
		if !ok {
			return false
		}
		rightRat, ok := new(big.Rat).SetString(right)
		if !ok {
			return false
		}
		resultRat, ok := new(big.Rat).SetString(result)
		if !ok {
			return false
		}
		return resultRat.Cmp(new(big.Rat).Add(leftRat, rightRat)) == 0
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 2000}); err != nil {
		t.Fatal(err)
	}
}
