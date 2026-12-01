// Package nids decodes NEXRAD Level III products 153 (N0B, super-resolution
// base reflectivity) and 94 (N0Q, digital base reflectivity) using only the
// standard library. The layout follows ICD 2620001 (RPG to Class 1 User):
// a WMO text header, the message header, the product description block and a
// symbology block, optionally bzip2-compressed, holding one Digital Radial
// Data Array packet (code 16). Values, masks, start angles, time and elevation
// reproduce Py-ART 2.2.5 bit for bit; gate spacing is the ICD's nominal
// 250 m (153) or 1000 m (94), where Py-ART derives 249.75 m and 999 m from
// the packet's cos(elevation) range-scale factor.
package nids
