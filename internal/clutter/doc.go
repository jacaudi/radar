// Package clutter decides which gates of a decoded sweep are not weather. It
// ports the Python clutter stack, built on Py-ART 2.2.5's GateFilter and
// correct/despeckle.py: invalid gates, a dBZ floor, a correlation-coefficient
// floor and a despeckle pass, one mask shared by both renderers.
package clutter
