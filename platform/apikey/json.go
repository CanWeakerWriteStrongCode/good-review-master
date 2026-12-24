package apikey

import "encoding/json"

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("[]")
	}
	return b
}

func jsonUnmarshal(b []byte, out any) error { return json.Unmarshal(b, out) }
