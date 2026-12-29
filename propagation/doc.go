// Package propagation calculates radio losses on terrestrial paths from 30 MHz to 100 GHz.
//
// The functions follow ITU-R recommendations. They do not read files and they do not keep state.
//
//	FreeSpace                       P.525
//	KnifeEdge, Diffraction          P.526, P.1812 (delta-Bullington)
//	GasAttenuation                  P.676-12, line-by-line
//	RainAttenuation, RainOutage     P.838-3 and P.530-17
//	MultipathOutage                 P.530-17
//	NoiseFactor                     P.372
//	Woodland                        P.833-10, terrestrial paths
//	P1812                           P.1812, area prediction from 30 MHz to 6 GHz
//	P2001                           P.2001-6, wide range prediction from 30 MHz to 50 GHz
//
// Units are: GHz, kilometres along the path, metres for heights, dB, and percent of time.
package propagation
