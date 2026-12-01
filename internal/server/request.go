package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

func readRequest(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	return readNamedRequest(w, r, maxBytes, dst, "request")
}

func readNamedRequest(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any, name string) error {
	body := http.MaxBytesReader(w, r.Body, maxBytes)
	defer body.Close()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalid("invalid " + name + ": " + err.Error())
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return invalid(name + " must contain one JSON object")
	}
	return nil
}
