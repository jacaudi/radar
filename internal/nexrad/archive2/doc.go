// Package archive2 decodes NEXRAD Level II Archive II volumes, and the
// concatenated real-time chunk sets that have the same framing, using only the
// standard library. The layout follows ICD 2620002 (RDA/RPG) and ICD 2620010
// (Archive II/User); scaling and masking reproduce Py-ART 2.2.5 bit for bit.
//
// An archive is a 24-byte volume header followed by LDM records: a big-endian
// int32 length and that many bytes of one bzip2 stream. Each stream holds
// messages, every one preceded by a 12-byte CTM header. The first record
// carries the metadata messages (Message 5 lists the VCP cuts); the others
// carry Message 31 radials.
package archive2
