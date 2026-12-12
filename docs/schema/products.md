# Radar Products

`GET /v1/scan/{site}?product=…` selects the product to draw. This page lists
the products, their units, and how each is coloured and masked.

## The Products

| `product=` | Level II (`source=l2`) | Level III (`source=l3`) | Unit |
|---|---|---|---|
| `base_reflectivity` | the default | — | dBZ |
| `N0B` | — | the default; NWS product N0B (code 153), 250 m gates | dBZ |
| `N0Q` | — | NWS product N0Q (code 94), 1 km gates | dBZ |
| `velocity` | moment VEL of the lowest Doppler cut | NWS product N0G (code 154) | kt |
| `correlation_coefficient` | moment RHO of the lowest surveillance cut | NWS product N0C (code 161) | unitless |
| `differential_reflectivity` | moment ZDR of the lowest surveillance cut | NWS product N0X (code 159) | dB |

Names are case-sensitive. Any other value, or a product the source does not
serve, is `400 unsupported`, and the detail lists the valid products. Leaving
`product` out serves the source's default, so existing requests are unchanged.

The metadata's `product` is what was served and `requested_product` what was
asked for. On Level III the served product is the NWS key, so
`?source=l3&product=velocity` reports `"product":"N0G"` and
`"requested_product":"velocity"`. On Level II both are the word.

### Level II Velocity Is Not Dealiased

Level II velocity is the moment as the radar recorded it. A wind faster than
the cut's Nyquist velocity (about 25–30 m/s at the lowest tilt) folds over to
the other sign. Level III `N0G` comes from the radar's product generator,
which dealiases it. Use `source=l3` when the velocity must be unfolded.

### A Volume's First Seconds

At the lowest tilts the radar scans the surveillance cut first and then the
Doppler cut. For the first 15–30 seconds of a Level II volume there is no
velocity in it yet. A `velocity` request in that window is served from the
volume before it, the newest velocity scan there is; `scan_time` in the
metadata says which. This is the rule `tilt` follows for a tilt the newest
volume has not reached ([#47](https://github.com/jacaudi/radar/issues/47)),
and it works the same way: `require=` steps back too, `at=` steps back only
from the newest volume, and the answer is `404 no_recent_scan` (`the volume
has not scanned VEL at tilt 1 (0.5°) yet`) when no earlier complete volume is
listed, or when a complete volume lacks the cut.

## Tilts

`tilt` selects the elevation for these products as for reflectivity. On
Level II every tilt has all three. On Level III each tilt is a product of its
own:

| `product=` | tilts | keys |
|---|---|---|
| `velocity` | 1–3 | `N0G`, `NAG`, `N1G` |
| `correlation_coefficient` | 1–6 | `N0C`, `NAC`, `N1C`, `NBC`, `N2C`, `N3C` |
| `differential_reflectivity` | 1–6 | `N0X`, `NAX`, `N1X`, `NBX`, `N2X`, `N3X` |

So `?source=l3&product=correlation_coefficient&tilt=3` serves `N1C`, with
`"product":"N1C","requested_product":"correlation_coefficient","tilt":3`. A
tilt past a product's list is `400 unsupported`, naming its tilts and keys.
The bucket publishes super-resolution velocity for the three lowest tilts
only.

## Masks and Floors

Reflectivity is drawn as before: the PNG drops gates below
`RENDER_CLUTTER_MIN_DBZ` and gates with a correlation coefficient below
`RENDER_CLUTTER_MIN_RHOHV`, and removes speckle. GeoJSON floors at `min_dbz`.

The other products are masked only where there is no data: below the radar's
threshold, range-folded, or beyond `RANGE_LIMIT_KM`. A dBZ floor means
nothing for velocity. A correlation-coefficient cut would erase the low values
that mark tornado debris, which is a large part of why that product is read.
`min_dbz` with one of these products is `400 unsupported` (`[min_dbz] is not
supported for product "velocity"`).

## Colour Scales

Each product has its own colour scale, defined in `internal/catalog`. The
scales are this project's own. Their scale points follow the published NWS
and Radar Operations Center (ROC) values below. No colour table is copied
from another source.

The colour bar gives every interval between two scale points the same width.
So the correlation coefficient's 0.95–1.00, where rain, snow and hail differ,
takes about a quarter of the bar.

| Product | Scale | Scale points |
|---|---|---|
| `velocity` | −100 to +100 kt, linear; greens towards the radar, reds away | every 20 kt |
| `correlation_coefficient` | 0.20 to 1.05 | 0.20, 0.45, 0.60, 0.70, 0.80, 0.85, 0.90, 0.93, 0.95, 0.97, 0.98, 0.99, 1.00, 1.05 |
| `differential_reflectivity` | −4 to +8 dB | −4, −2, −0.5, 0, 0.5, 1, 1.5, 2, 2.5, 3, 4, 5, 6, 8 |

Values past a scale's ends take its end colours.

Sources:

- ROC, [ICD 2620003 Product Specification](https://www.roc.noaa.gov/interface-control-documents.php),
  build 24.0: section 2 annotates mean radial velocity in knots; section 48
  gives differential reflectivity's range as −7.9 to +7.9 dB; section 49 gives
  the correlation coefficient's as 0.2 to 1.05.
- ROC, [ICD 2620001 RPG to Class 1 User](https://www.roc.noaa.gov/interface-control-documents.php),
  build 24.0, section 3: the data levels and scaling of codes 154, 159 and 161,
  and code 154's extremes, −247 to +245 kt.
- NOAA JetStream, [Radar Images: Velocity](https://www.noaa.gov/jetstream/velocity):
  green for winds towards the radar (negative), red away.
- NOAA JetStream, [Dual Polarization](https://www.noaa.gov/jetstream/dual-polarization):
  correlation coefficient below 0.80 non-meteorological, 0.80–0.97
  non-uniform precipitation, above 0.97 uniform precipitation.
- NWS Corpus Christi, [Dual-Pol Reference Guide](https://www.weather.gov/media/crp/DualPol_OnePager.pdf):
  tornado debris at a correlation coefficient below 0.85 and a differential
  reflectivity near 0, hail at 0.85–1.00, a three-body scatter spike below
  0 dB, pure heavy rain at 4–6 dB.
- NWS Louisville, [What is Dual-Polarization Radar](https://www.weather.gov/media/lmk/soo/Dual_Pol_Overview.pdf):
  differential reflectivity above 1 dB for rain, 0.2–0.5 dB for snow (higher
  when wet or melting), −1 to +1 dB for hail.

## GeoJSON Bands

Reflectivity keeps `GEOJSON_DBZ_LEVELS` and its `dbz_min`/`dbz_max`
properties. Each other product has fixed levels: its scale points (velocity
every 10 kt), with outer bands that reach the product's extremes, so every
value falls in a band. A band's properties carry `value_min`, `value_max` and
`unit` in place of `dbz_min` and `dbz_max`:

```json
{"stroke":"#007300","stroke-width":1,"stroke-opacity":1,"fill":"#007300",
 "fill-opacity":0.9,"title":"-30 to -20 kt","value_min":-30,"value_max":-20,"unit":"kt"}
```

## Caching

The product is part of the payload's identity: the requested product and the
served product are both in the cache key and the `ETag`
([HTTP caching](scan-http-caching.md)). Two products of one volume never share
a payload.
