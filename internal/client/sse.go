package client

import (
	"bufio"
	"io"
	"strings"
)

func readSSE(r io.Reader, emit func(string, []byte) error) error {
	scanner := bufio.NewScanner(r)
	// A log line can expand to six bytes per source byte as JSON.
	const maxEvent = 7 << 20
	scanner.Buffer(make([]byte, 4096), maxEvent)
	var kind string
	var data []byte
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) != 0 {
				if err := emit(kind, data[:len(data)-1]); err != nil {
					return err
				}
			}
			kind, data = "", data[:0]
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			kind = value
		case "data":
			if len(data)+len(value)+1 > maxEvent {
				return bufio.ErrTooLong
			}
			data = append(data, value...)
			data = append(data, '\n')
		}
	}
	return scanner.Err()
}
