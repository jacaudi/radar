package archive2

import "testing"

func TestEndsVolumeOnFixtures(t *testing.T) {
	for name, want := range map[string]bool{
		"KATX_test.ar2v.gz": true, // read with readFixture
		"l2_storm.bin":      true,
		"l2_progress.bin":   false,
		"smoke_l2.bin":      false,
	} {
		got, err := EndsVolume(t.Context(), readFixture(t, name))
		if err != nil || got != want {
			t.Errorf("%s: EndsVolume = %v, %v; want %v, nil", name, got, err, want)
		}
	}
}

// A whole volume cut before its last LDM record no longer ends the volume.
func TestEndsVolumeFalseWhenLastRecordMissing(t *testing.T) {
	raw, err := inflate(readFixture(t, "KATX_test.ar2v.gz"), newBudget(defaultLimits()))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := splitRecords(raw)
	if err != nil {
		t.Fatal(err)
	}
	cut := head(t, raw, len(recs)-1) // every record but the last
	got, err := EndsVolume(t.Context(), cut)
	if err != nil || got {
		t.Fatalf("EndsVolume = %v, %v; want false, nil", got, err)
	}
}

// 0x84 is end of volume with the bad-data bit (ICD Table III-C). The stdlib
// has no bzip2 writer, so this is pinned on the parser and the predicate.
func TestRadialStatusBadDataBit(t *testing.T) {
	body := make([]byte, msg31FixedLen) // no data blocks: body[30:32] == 0
	body[21] = 0x84
	r, err := parseMessage31(body, newBudget(defaultLimits()))
	if err != nil || r.status != 0x84 || !endsVolumeStatus(r.status) {
		t.Fatalf("status = %#x, err = %v; want 0x84 and endsVolumeStatus true", r.status, err)
	}
	for _, st := range []uint8{0, 1, 2, 3, 5, 0x82} {
		if endsVolumeStatus(st) {
			t.Errorf("endsVolumeStatus(%#x) = true", st)
		}
	}
}

func TestEndsVolumeHostileInput(t *testing.T) {
	whole, err := inflate(readFixture(t, "KATX_test.ar2v.gz"), newBudget(defaultLimits()))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := EndsVolume(t.Context(), whole[:volumeHeaderLen]); got || err != nil {
		t.Errorf("header only: EndsVolume = %v, %v; want false, nil (no records)", got, err)
	}
	for name, raw := range map[string][]byte{
		"empty":       nil,
		"not archive": []byte("hello"),
		"hostile":     hostileArchive(t, 1),
	} {
		if got, err := EndsVolume(t.Context(), raw); got || err == nil {
			t.Errorf("%s: EndsVolume = %v, %v; want false and an error", name, got, err)
		}
	}
}
