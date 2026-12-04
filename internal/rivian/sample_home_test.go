package rivian

import (
	"context"
	"testing"
	"time"
)

// The sample home's surroundings, from OpenStreetMap (© OpenStreetMap
// contributors, ODbL), fetched Dec 4 2026, as closed rings of {lat, lon}.
var (
	// sampleLotD is way 30930090: amenity=parking, parking=surface,
	// surface=asphalt, ref=Lot D, the Rose Bowl's public parking.
	sampleLotD = [][2]float64{
		{34.163035, -118.166266}, {34.1630223, -118.1663228}, {34.1630236, -118.1664179},
		{34.1629928, -118.166517}, {34.1621845, -118.1661125}, {34.1622222, -118.1660056},
		{34.1620902, -118.1659392}, {34.1618118, -118.165796}, {34.1618153, -118.1655784},
		{34.1619059, -118.1653022}, {34.1619304, -118.1653159}, {34.1619588, -118.1652295},
		{34.1631606, -118.165835}, {34.1631363, -118.1659062}, {34.1631631, -118.1659186},
		{34.163035, -118.166266},
	}
	// sampleRoseBowl is way 5208863: leisure=stadium, the Rose Bowl
	// Stadium's outline (the bowl and its field).
	sampleRoseBowl = [][2]float64{
		{34.1625205, -118.1678775}, {34.1625401, -118.1677729}, {34.162542, -118.1676551},
		{34.1625348, -118.1675391}, {34.1625112, -118.1674114}, {34.1624738, -118.1672935},
		{34.1624331, -118.1671981}, {34.1623868, -118.1671042}, {34.162298, -118.1669785},
		{34.1621937, -118.1668613}, {34.1620815, -118.166758}, {34.1619553, -118.1666732},
		{34.1617908, -118.1665843}, {34.1616489, -118.1665226}, {34.161527, -118.1664912},
		{34.161427, -118.1664764}, {34.1613017, -118.1664624}, {34.1611354, -118.166465},
		{34.1610197, -118.1664808}, {34.1608971, -118.1665066}, {34.1607939, -118.1665379},
		{34.1606803, -118.1665869}, {34.1605951, -118.1666363}, {34.1605035, -118.1667003},
		{34.1603924, -118.1667941}, {34.1602972, -118.1668994}, {34.1602291, -118.1669994},
		{34.1601774, -118.1671074}, {34.1601418, -118.1672091}, {34.160114, -118.167308},
		{34.1601021, -118.1673959}, {34.1600987, -118.167442}, {34.1601003, -118.1675705},
		{34.1601117, -118.1676882}, {34.1601353, -118.1678289}, {34.1601724, -118.1679376},
		{34.1602293, -118.1680546}, {34.1602886, -118.1681615}, {34.1603812, -118.1682761},
		{34.1604754, -118.168374}, {34.1603926, -118.1685014}, {34.1605648, -118.1686424},
		{34.1605866, -118.1686058}, {34.1607088, -118.1686841}, {34.1608576, -118.1687561},
		{34.1610079, -118.1688197}, {34.1611354, -118.1688445}, {34.1611307, -118.1688845},
		{34.1610841, -118.1688775}, {34.161065, -118.169056}, {34.1612673, -118.1690885},
		{34.1612855, -118.1689131}, {34.1612169, -118.168905}, {34.1612221, -118.1688553},
		{34.1613966, -118.1688715}, {34.1615655, -118.1688519}, {34.1617076, -118.1688293},
		{34.1618944, -118.1687746}, {34.1619138, -118.1688068}, {34.1620582, -118.1687318},
		{34.1620077, -118.1685801}, {34.1620878, -118.1685393}, {34.1621906, -118.1684566},
		{34.1622915, -118.1683577}, {34.1623739, -118.1682434}, {34.1624153, -118.1681816},
		{34.1624589, -118.1680858}, {34.1624907, -118.1679889}, {34.1625205, -118.1678775},
	}
)

// inRing is the even-odd point-in-polygon test on a closed ring.
func inRing(ring [][2]float64, lat, lon float64) bool {
	in := false
	for i := 1; i < len(ring); i++ {
		a, b := ring[i-1], ring[i]
		if (a[0] > lat) != (b[0] > lat) && lon < (b[1]-a[1])*(lat-a[0])/(b[0]-a[0])+a[1] {
			in = !in
		}
	}
	return in
}

// The demo's home is a public parking lot, not the stadium: the old
// point (34.1613, -118.1676) sat on the Rose Bowl's playing field.
func TestSampleHomeIsInLotDNotTheStadium(t *testing.T) {
	for _, r := range [][][2]float64{sampleLotD, sampleRoseBowl} {
		if r[0] != r[len(r)-1] {
			t.Fatalf("ring not closed: %v ... %v", r[0], r[len(r)-1])
		}
	}
	if !inRing(sampleRoseBowl, 34.1613, -118.1676) || inRing(sampleLotD, 34.1613, -118.1676) {
		t.Fatal("the rings don't place the old home on the field: the test can't tell the two apart")
	}
	h := SampleHome
	if !inRing(sampleLotD, h.Lat, h.Lon) {
		t.Errorf("SampleHome %v is outside Rose Bowl Lot D (OSM way 30930090)", h)
	}
	if inRing(sampleRoseBowl, h.Lat, h.Lon) {
		t.Errorf("SampleHome %v is inside the Rose Bowl Stadium (OSM way 5208863)", h)
	}
}

// The replayed odometer at a few wall times, as the build before the home moved (main at ddab8626, home 34.1613,-118.1676) shows
// it: each is the reading after that loop's largest shortfall, parked. Moving the home made a loop 37.85 mi shorter; the corpus starts
// higher (sampleStartOdoMi) so a deploy over that build never shows the odometer running backwards.
func TestSampleOdometerNeverBelowTheOldHomeBuild(t *testing.T) {
	ctx := context.Background()
	feed := NewSampleReplayFeed(nil, 24*time.Hour, nil)
	for _, p := range []struct {
		at    string
		oldMi float64
	}{
		{"2026-12-04T22:00:00Z", 31087.09},
		{"2026-12-18T12:40:00Z", 31494.44},
		{"2027-02-01T12:45:00Z", 33985.09},
		{"2027-03-18T12:50:00Z", 36475.74},
		{"2027-06-16T13:00:00Z", 41457.04},
		{"2027-12-13T13:20:00Z", 51419.65},
		{"2028-06-10T13:40:00Z", 61382.26},
		{"2029-06-05T14:20:00Z", 81307.47},
		{"2031-10-08T15:50:00Z", 128629.85},
	} {
		at, err := time.Parse(time.RFC3339, p.at)
		if err != nil {
			t.Fatal(err)
		}
		fs, err := feed.frames(ctx, at.Add(-15*time.Minute), at.Add(time.Second))
		if err != nil || len(fs) == 0 {
			t.Fatalf("%s: %d frames, %v", p.at, len(fs), err)
		}
		got := fs[len(fs)-1].OdometerKm * kmToMi
		if got < p.oldMi {
			t.Errorf("%s: odometer %.2f mi, below the old home build's %.2f", p.at, got, p.oldMi)
		}
	}
}
