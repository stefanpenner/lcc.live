package main

import "testing"

func FuzzParseDevices(f *testing.F) {
	f.Add([]byte(twoPhones))
	f.Add([]byte(`{"devices":null}`))
	f.Add([]byte(`{`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		defer func() {
			if recover() != nil {
				t.Fatal("panic")
			}
		}()
		_, _ = ParseDevices(raw)
	})
}

func FuzzParseStreams(f *testing.F) {
	f.Add([]byte(`{"url":"http://127.0.0.1:3200"}`))
	f.Add([]byte(`[{"url":""},{"url":"http://127.0.0.1:3201"}]`))
	f.Add([]byte(`noise {"url":"http://127.0.0.1:3200"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		defer func() {
			if recover() != nil {
				t.Fatal("panic")
			}
		}()
		list, err := ParseStreams(raw)
		if err != nil {
			return
		}
		_ = PreviewURL(list)
	})
}
