package propagation

import "math"

// WoodlandSpecific returns the loss of trees in leaf in dB for each metre. It follows the lines of figure 2 of P.833-10. The
// figure ends at 30 GHz, so higher frequencies are an extrapolation. Trees without leaves have approximately 20 % less loss.
func WoodlandSpecific(ghz float64, pol Polarization) float64 {
	if ghz < 1 && pol == Vertical {
		return .2 * math.Pow(ghz, math.Log(10)/math.Log(1/.03)) // 0.02 dB/m at 30 MHz
	}
	return .2 * ghz
}

// WoodlandLimit returns the largest loss of woodland in dB for a site in the trees, because the wave can also go over them. The
// constants are for mixed forest near St. Petersburg, 106 MHz to 2.1 GHz, with trees of 12 to 16 m. This is the forest in P.833-10
// that is most similar to the forests in Poland. Other frequencies are an extrapolation.
func WoodlandLimit(ghz float64) float64 { return 1.37 * math.Pow(ghz*1000, .42) }

// Woodland returns the loss of a path through trees, in addition to all other losses. If one site is in the trees, the loss has
// the limit WoodlandLimit. If not, the caller must compare it with the loss of the path over the trees.
func Woodland(ghz, metres float64, pol Polarization, siteInTrees bool) float64 {
	l := math.Max(0, metres) * WoodlandSpecific(ghz, pol)
	if !siteInTrees {
		return l
	}
	m := WoodlandLimit(ghz)
	return m * -math.Expm1(-l/m)
}
