package emulator

import (
	"math"
	"time"
)

// Site is a physical location the emulated fleet is deployed across, with the
// climate profile that drives ambient-coupled telemetry. It is a port of
// SiteDescriptor in frontend/src/services/simulator/locations.ts; UI-only
// group membership is omitted.
type Site struct {
	ID, Name, City, Region string
	Lat, Lng               float64
	// SpreadKm is the radius within which devices are scattered.
	SpreadKm float64
	// AmbientMean is the mean outdoor temperature in degrees C.
	AmbientMean float64
	// AmbientSwing is half the peak-to-trough daily swing in degrees C.
	AmbientSwing float64
	// HumidityMean is the mean outdoor relative humidity, percent.
	HumidityMean float64
	// UTCOffsetHours is the local offset from UTC, so the daily cycle peaks
	// mid-afternoon local time.
	UTCOffsetHours float64
	// DeviceTypes lists the device classes this site hosts.
	DeviceTypes []string
	// Weight is the relative share of the fleet deployed here.
	Weight float64
}

// Sites is the fixed set of deployment sites, in the same order as the
// frontend simulator so seeded selection matches.
var Sites = []Site{
	{ID: "site-lagos-cold", Name: "Lagos Cold Storage", City: "Lagos", Region: "West Africa",
		Lat: 6.4541, Lng: 3.3947, SpreadKm: 1.6, AmbientMean: 28.5, AmbientSwing: 3.8, HumidityMean: 78, UTCOffsetHours: 1,
		DeviceTypes: []string{"cold-storage-sensor", "temperature-sensor", "humidity-sensor", "industrial-gateway", "energy-monitor"},
		Weight:      16},
	{ID: "site-lagos-warehouse", Name: "Lagos Warehouse", City: "Lagos", Region: "West Africa",
		Lat: 6.5244, Lng: 3.3792, SpreadKm: 2.4, AmbientMean: 28.9, AmbientSwing: 4.2, HumidityMean: 76, UTCOffsetHours: 1,
		DeviceTypes: []string{"temperature-sensor", "humidity-sensor", "motion-sensor", "industrial-gateway", "smart-meter", "air-quality-sensor"},
		Weight:      14},
	{ID: "site-ikeja-fleet", Name: "Ikeja Distribution Hub", City: "Ikeja", Region: "West Africa",
		Lat: 6.6018, Lng: 3.3515, SpreadKm: 14, AmbientMean: 29.4, AmbientSwing: 4.6, HumidityMean: 72, UTCOffsetHours: 1,
		DeviceTypes: []string{"vehicle-tracker", "gps-tracker", "cold-storage-sensor"},
		Weight:      13},
	{ID: "site-rotterdam-port", Name: "Rotterdam Port Terminal", City: "Rotterdam", Region: "Western Europe",
		Lat: 51.9244, Lng: 4.4777, SpreadKm: 6.5, AmbientMean: 11.2, AmbientSwing: 5.4, HumidityMean: 81, UTCOffsetHours: 2,
		DeviceTypes: []string{"cold-storage-sensor", "industrial-gateway", "gps-tracker", "energy-monitor", "air-quality-sensor"},
		Weight:      12},
	{ID: "site-munich-factory", Name: "Munich Factory Floor", City: "Munich", Region: "Central Europe",
		Lat: 48.1351, Lng: 11.582, SpreadKm: 1.1, AmbientMean: 10.8, AmbientSwing: 7.2, HumidityMean: 68, UTCOffsetHours: 2,
		DeviceTypes: []string{"industrial-gateway", "temperature-sensor", "smart-meter", "energy-monitor", "motion-sensor"},
		Weight:      13},
	{ID: "site-nairobi-agri", Name: "Nairobi Agricultural Site", City: "Nairobi", Region: "East Africa",
		Lat: -1.2921, Lng: 36.8219, SpreadKm: 22, AmbientMean: 20.6, AmbientSwing: 7.8, HumidityMean: 62, UTCOffsetHours: 3,
		DeviceTypes: []string{"temperature-sensor", "humidity-sensor", "air-quality-sensor", "gps-tracker"},
		Weight:      9},
	{ID: "site-singapore-retail", Name: "Singapore Retail Network", City: "Singapore", Region: "Southeast Asia",
		Lat: 1.3521, Lng: 103.8198, SpreadKm: 11, AmbientMean: 27.8, AmbientSwing: 2.6, HumidityMean: 84, UTCOffsetHours: 8,
		DeviceTypes: []string{"temperature-sensor", "humidity-sensor", "motion-sensor", "air-quality-sensor", "smart-meter", "cold-storage-sensor"},
		Weight:      11},
	{ID: "site-austin-office", Name: "Austin Operations Office", City: "Austin", Region: "North America",
		Lat: 30.2672, Lng: -97.7431, SpreadKm: 0.8, AmbientMean: 21.4, AmbientSwing: 8.6, HumidityMean: 59, UTCOffsetHours: -5,
		DeviceTypes: []string{"temperature-sensor", "motion-sensor", "air-quality-sensor", "energy-monitor", "industrial-gateway"},
		Weight:      12},
}

const (
	msPerHour = 3_600_000.0
	msPerDay  = 86_400_000.0
	// kmPerDegreeLat is the length of a degree of latitude. Longitude is
	// scaled by cos(lat).
	kmPerDegreeLat = 110.574
	earthRadiusKm  = 6371.0
)

func epochMillis(ts time.Time) float64 { return float64(ts.UnixMilli()) }

// localHours is the site-local hour of day, fractional.
func localHours(s Site, ms float64) float64 {
	return math.Mod(ms/msPerHour+s.UTCOffsetHours, 24)
}

// dailyPhase places the temperature peak at 15:00 local time.
func dailyPhase(s Site, ms float64) float64 {
	return ((localHours(s, ms) - 15) / 24) * math.Pi * 2
}

// AmbientTemperature is the site-local outdoor temperature at ts: a daily
// sinusoid peaking at 15:00 local plus a slow seasonal term.
func AmbientTemperature(s Site, ts time.Time) float64 {
	ms := epochMillis(ts)
	daily := math.Cos(dailyPhase(s, ms)) * s.AmbientSwing
	dayOfYear := math.Mod(ms/msPerDay, 365.25)
	seasonal := math.Sin((dayOfYear/365.25)*math.Pi*2) * s.AmbientSwing * 0.35
	return s.AmbientMean + daily + seasonal
}

// AmbientHumidity is the site-local relative humidity at ts, inversely
// correlated with temperature.
func AmbientHumidity(s Site, ts time.Time) float64 {
	return s.HumidityMean - math.Cos(dailyPhase(s, epochMillis(ts)))*7
}

// activityLevel is a 0-1 occupancy/load curve peaking in the working day.
func activityLevel(s Site, ms float64) float64 {
	hours := localHours(s, ms)
	dayOfWeek := int(math.Floor(ms/msPerDay+4)) % 7
	weekend := dayOfWeek == 0 || dayOfWeek == 6
	bump := math.Exp(-((hours - 13) * (hours - 13)) / (2 * 5 * 5))
	if weekend {
		return 0.22 + bump*0.3
	}
	return 0.18 + bump*0.82
}

// offsetByKm shifts a point by a distance in km.
func offsetByKm(lat, lng, northKm, eastKm float64) (float64, float64) {
	latitude := lat + northKm/kmPerDegreeLat
	lngScale := kmPerDegreeLat * math.Cos(lat*math.Pi/180)
	return latitude, lng + eastKm/math.Max(lngScale, 1e-6)
}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const toRad = math.Pi / 180
	dLat := (lat2 - lat1) * toRad
	dLng := (lng2 - lng1) * toRad
	a := math.Pow(math.Sin(dLat/2), 2) +
		math.Cos(lat1*toRad)*math.Cos(lat2*toRad)*math.Pow(math.Sin(dLng/2), 2)
	return 2 * earthRadiusKm * math.Asin(math.Min(1, math.Sqrt(a)))
}

func bearingTo(lat1, lng1, lat2, lng2 float64) float64 {
	const toRad = math.Pi / 180
	y := math.Sin((lng2-lng1)*toRad) * math.Cos(lat2*toRad)
	x := math.Cos(lat1*toRad)*math.Sin(lat2*toRad) -
		math.Sin(lat1*toRad)*math.Cos(lat2*toRad)*math.Cos((lng2-lng1)*toRad)
	return math.Atan2(y, x) * 180 / math.Pi
}
