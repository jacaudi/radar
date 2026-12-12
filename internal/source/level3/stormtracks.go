package level3

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jacaudi/radar/internal/geo"
	"github.com/jacaudi/radar/internal/nexrad/nids"
	"github.com/jacaudi/radar/internal/scan"
)

const (
	// productNST is Storm Tracking Information, product 58.
	productNST = "NST"
	// stormTrackWindow is how much older than the scan its tracks may be
	// (owner, issue #49, 2026-12-12). An NST is published about six minutes
	// after its volume starts, so the newest scan usually gets the previous
	// volume's tracks.
	stormTrackWindow = 20 * time.Minute
	// metresPerIJ is the size of a step of the NST's I,J screen coordinates.
	metresPerIJ = 250.0
)

// StormTracks is the storm-track overlay: the radar's NST product drawn over
// a scan of either source (issue #49). It serves both of its names,
// scan.OverlayStormTracks and scan.OverlayStormTrackHistory, from one NST.
type StormTracks struct{ s *Source }

// StormTracks returns the storm-track overlay reading s's bucket.
func (s *Source) StormTracks() StormTracks { return StormTracks{s: s} }

// Match returns the NST to draw over ref: the newest whose volume time (its
// key time) is at or before the scan's and at most stormTrackWindow older,
// or nil when there is none. A Level II ref's ScanTime is its volume start,
// a Level III ref's the cut's time; the rule is the same for both.
func (t StormTracks) Match(ctx context.Context, ref scan.Ref) (*scan.Ref, error) {
	return t.s.newestIn(ctx, ref.Site, productNST, productNST, ref.ScanTime.Add(-stormTrackWindow), ref.ScanTime)
}

// Load downloads and decodes the NST m, sets dst.StormTracks with every
// position as [lon, lat] and the tracks names asks for, and returns one
// status per name, in names' order.
func (t StormTracks) Load(ctx context.Context, m scan.Ref, names []string, dst *scan.Overlays) ([]scan.OverlayStatus, error) {
	raw, err := t.s.Download(ctx, m)
	if err != nil {
		return nil, err
	}
	p, err := nids.DecodeNST(ctx, raw)
	if err != nil {
		return nil, err
	}
	lonLat := func(pt nids.NSTPoint) [2]float64 {
		x, y := float64(pt.I), float64(pt.J)
		lat, lon := geo.Direct(p.Lat, p.Lon, math.Atan2(x, y), math.Hypot(x, y)*metresPerIJ)
		return [2]float64{lon, lat}
	}
	lonLats := func(pts []nids.NSTPoint) [][2]float64 {
		if len(pts) == 0 {
			return nil
		}
		out := make([][2]float64, len(pts))
		for i, pt := range pts {
			out[i] = lonLat(pt)
		}
		return out
	}
	st := &scan.StormTracks{
		VolumeTime: p.VolumeTime.UTC(), Cells: make([]scan.StormCell, len(p.Cells)),
		Forecast: slices.Contains(names, scan.OverlayStormTracks), History: slices.Contains(names, scan.OverlayStormTrackHistory),
	}
	for i, c := range p.Cells {
		st.Cells[i] = scan.StormCell{ID: c.ID, MaxDBZ: c.MaxDBZ, Current: lonLat(c.Current), Past: lonLats(c.Past), Forecast: lonLats(c.Forecast)}
	}
	dst.StormTracks = st
	sts := make([]scan.OverlayStatus, len(names))
	for i, n := range names {
		sts[i] = scan.StormTracksStatus(n, st.VolumeTime, len(st.Cells), &st.Shown)
	}
	return sts, nil
}
