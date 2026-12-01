package main

import (
	"strings"
	"testing"
)

const benchstatHeader = ",old.txt,,new.txt,,,\n,sec/op,CI,sec/op,CI,vs base,P\n"

func TestCompareRowFails(t *testing.T) {
	tests := []struct {
		name     string
		row      string
		wantFail bool
	}{
		{"slower_and_significant", "BenchSlow,1e-06,2%,1.12e-06,2%,+12.00%,p=0.010 n=10\n", true},
		{"slower_but_not_significant", "BenchNoisy,1e-06,2%,1.12e-06,2%,+12.00%,p=0.200 n=10\n", false},
		{"faster_and_significant", "BenchFast,1e-06,2%,8e-07,2%,-20.00%,p=0.010 n=10\n", false},
		{"unchanged", "BenchSame,1e-06,2%,1e-06,2%,~,p=1.000 n=10\n", false},
		{"slower_under_threshold", "BenchSmall,1e-06,2%,1.08e-06,2%,+8.00%,p=0.010 n=10\n", false},
		{"geomean_is_not_a_row", "geomean,1e-06,,1.2e-06,,+20.00%,\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := failures(strings.NewReader(benchstatHeader + tc.row))
			if err != nil {
				t.Fatalf("failures: %v", err)
			}
			if (len(got) > 0) != tc.wantFail {
				t.Errorf("failures = %v, want fail=%v", got, tc.wantFail)
			}
		})
	}
}

func TestCompareSeveralTables(t *testing.T) {
	in := benchstatHeader + "A,1,2%,1,2%,~,p=1.000 n=10\n\n" +
		",old.txt,,new.txt,,,\n,B/op,CI,B/op,CI,vs base,P\nB,1,2%,2,2%,+100.00%,p=0.001 n=10\n"
	got, err := failures(strings.NewReader(in))
	if err != nil {
		t.Fatalf("failures: %v", err)
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "B ") {
		t.Errorf("failures = %v, want just B", got)
	}
}
