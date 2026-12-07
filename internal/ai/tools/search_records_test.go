package tools

import "testing"

func TestParseSearchRecordsCountAcceptsMissingNUL(t *testing.T) {
	req := searchRequest{mode: searchOutputCount}
	records := parseSearchRecords(req, "with:colon.go\x003\nplain.go:2\ninvalid\n", true, false, false)
	if len(records) != 2 {
		t.Fatalf("records = %+v, want NUL and colon-separated counts", records)
	}
	if records[0].path != "with:colon.go" || records[0].count != 3 {
		t.Fatalf("NUL-separated record = %+v", records[0])
	}
	if records[1].path != "plain.go" || records[1].count != 2 {
		t.Fatalf("colon-separated record = %+v", records[1])
	}
}
