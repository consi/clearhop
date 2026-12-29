package propagation

import "math"

// Environment is the type of area around a receiver. It sets the man-made noise.
type Environment uint8

const (
	QuietRural Environment = iota
	Rural
	Residential
	City
)

// ThermalNoise returns the thermal noise power in dBm for a bandwidth in MHz.
func ThermalNoise(mhz float64) float64 { return -174 + 60 + 10*math.Log10(mhz) }

// NoiseFactor returns the system noise figure in dB: receiver, man-made noise and galactic noise together. Above 1 GHz only
// the receiver is important.
func NoiseFactor(ghz, receiverDB float64, env Environment) float64 {
	f := math.Pow(10, receiverDB/10)
	mhz := ghz * 1000
	if mhz <= 1000 {
		c := [...][2]float64{{53.6, 28.6}, {67.2, 27.7}, {72.5, 27.7}, {76.8, 27.7}}[env]
		f += math.Pow(10, (c[0]-c[1]*math.Log10(mhz))/10)
		f += math.Pow(10, (52-23*math.Log10(mhz))/10)
	}
	return 10 * math.Log10(f)
}
