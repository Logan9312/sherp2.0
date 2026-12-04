package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestSheetRecordsPreserveDisplayedPrefixes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("valueRenderOption") != "FORMATTED_VALUE" {
			t.Error("request should preserve formatted cells")
		}
		_, _ = w.Write([]byte(`{"values":[
			["Question","Answer","Count","Category","Prefix"],
			["First","One",1,"General","001"],
			["Second",true,1,"General",1]
		]}`))
	}))
	defer server.Close()
	sheet := sheet{client: server.Client(), base: server.URL, title: "'FAQ'"}
	got, err := sheet.records()
	if err != nil {
		t.Fatal(err)
	}
	want := []faqRecord{{"First", "One", "001", 2}, {"Second", "True", "1", 3}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
