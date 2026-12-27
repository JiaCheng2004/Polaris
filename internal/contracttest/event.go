package contracttest

import (
	"bytes"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Value compares a JSON value with a schema of the HTTP contract,
// spec/openapi/polaris.v1.yaml.
func Value(schema string, value []byte) error { return compare(httpContract, schema, value) }

// Event compares a message of a WebSocket with a schema of the streaming contract,
// spec/asyncapi/polaris.v1.yaml.
func Event(schema string, message []byte) error { return compare(streamingContract, schema, message) }

func compare(file, schema string, text []byte) error {
	contract, err := load()
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(text))
	if err != nil {
		return err
	}
	if err := contract.checkIn(file, "/components/schemas/"+escape(schema), value); err != nil {
		return fmt.Errorf("%.500s is not a valid %s:\n%w", text, schema, err)
	}
	return nil
}
