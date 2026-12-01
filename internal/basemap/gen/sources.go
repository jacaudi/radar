package main

import "github.com/jacaudi/radar/internal/basemap"

// pinnedBase is the Natural Earth v5.1.2 tree the shapefiles come from.
const pinnedBase = "https://raw.githubusercontent.com/nvkelso/natural-earth-vector/v5.1.2"

// source is one shapefile pair (path without extension) with the sha256 of each
// member as downloaded once from pinnedBase, and how to turn it into layers.
type source struct {
	path           string
	shpSHA, dbfSHA string
	build          func(recs []shpRecord, attrs *dbf) ([]layerFile, error)
}

// pinnedSources lists the nine shapefile pairs. A mismatching hash fails the
// run: the data is pinned, not "whatever the tag serves today".
func pinnedSources() []source {
	return []source{
		{path: "10m_physical/ne_10m_land", shpSHA: "4cad3a49bc75c1a4c2f3d7efae04f2f8e63151c96764b2658effabf524331fa6", dbfSHA: "e422520372e65c6fb8220888580e5331d04699bcd71c27e53ad42e241a531cbd", build: polygons(basemap.LandFile)},
		{path: "10m_physical/ne_10m_lakes", shpSHA: "11064fa55ed91b56a0d86733643c1a5bfcc137fdf044e83f471978a5b86617e1", dbfSHA: "0edaa87f76c2221c986f0796ce0b54b1c418e9032afba46f8e302edc41193495", build: polygons(basemap.LakesFile)},
		{path: "10m_physical/ne_10m_lakes_north_america", shpSHA: "e13203fc71f68add671f2f8ca221b176eb59ec29d23df429ca0c077036aff3c2", dbfSHA: "146390d57bdbf7e7eb012d3fbd114272571aa861535a7f242e7b95b2009dfdc9", build: polygons(basemap.LakesNAFile)},
		{path: "10m_cultural/ne_10m_admin_2_counties_lakes", shpSHA: "3b2d28346a793500f855f130bbebe4562f17427a7b170f0aaec8bdefcb51114e", dbfSHA: "5f8a71a570b35a6164ce29dffce34bf69b05f1512f69626a6e8327bc22d25b3f", build: outlines(basemap.CountiesFile)},
		{path: "50m_cultural/ne_50m_admin_1_states_provinces_lakes", shpSHA: "3a0db12f682e55b8dfe130f67c43f75773d02e75baedc063e64a738cae3286cb", dbfSHA: "1e0fc3231509e2506f26d622dbbadc0f36d0ccbf97862941ac9e98cb9c604223", build: outlines(basemap.StatesFile)},
		{path: "50m_physical/ne_50m_coastline", shpSHA: "797d675af9613f80b51ab6049fa32e589974d7a97c6497ca56772965f179ed26", dbfSHA: "f100fa5a99786c63ec9eb2cd430e389bc6235b8e26d2712d33f9bfd6cb6aadfc", build: outlines(basemap.CoastlineFile)},
		{path: "50m_cultural/ne_50m_admin_0_boundary_lines_land", shpSHA: "16950c1695e39b2721f0c19ecd3b4be6a13565c6c8cbe61b2b834694984a9c40", dbfSHA: "3b817d0866bc0e90032831ad0630125bf1fa3dcc7040bedc379605b9e7d59543", build: outlines(basemap.BordersFile)},
		{path: "10m_cultural/ne_10m_roads", shpSHA: "b609e6b86218bd0822c0bb251749eed7ac6bc01675381a35ae3bab7a916544b2", dbfSHA: "b7b8ca994d4f9edd91baa307b242e6ce6e3353d8f706e872be0138c223d70513", build: roads},
		{path: "10m_cultural/ne_10m_populated_places", shpSHA: "f4073365d248dfe35a44cca6715bf5b4812fa723294ed6a37043d7a3e09cc998", dbfSHA: "eff834a8727e06f28fc52b04393c462d074aecf9a7acd1b870e766240a995b6c", build: places},
	}
}
