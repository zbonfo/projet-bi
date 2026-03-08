package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	_ "github.com/microsoft/go-mssqldb"
)

// représente une entrée de code postal belge avec ses infos géographiques
type PostalEntry struct {
	PostalCode string
	PlaceName  string
	Province   string
	Region     string
	Lat        float64
	Lon        float64
}

// structure du json téléchargé depuis jief/zipcode-belgium
type zipcodeRecord struct {
	Zip  string  `json:"zip"`
	City string  `json:"city"`
	Lat  float64 `json:"lat"`
	Lng  float64 `json:"lng"`
}

func main() {
	solarOnly := flag.Bool("solar-only", true, "inclure uniquement les codes postaux présents dans les tables solaires (défaut: true)")
	flag.Parse()

	// demande la connection string à l'utilisateur
	fmt.Print("Connection string: ")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Scan()
	connString := strings.TrimSpace(scanner.Text())
	if connString == "" {
		log.Fatal("connection string vide")
	}

	db, err := sql.Open("sqlserver", connString)
	if err != nil {
		log.Fatal("Error creating connection: ", err.Error())
	}
	defer db.Close()

	ctx := context.Background()
	if err = db.PingContext(ctx); err != nil {
		log.Fatal("Error connecting to database: ", err.Error())
	}
	fmt.Println("Connected to database")

	// on charge tous les codes postaux belges depuis github
	entries, err := loadBelgianPostalData()
	if err != nil {
		log.Fatal("Error loading postal data: ", err)
	}
	fmt.Printf("Loaded %d postal code entries.\n", len(entries))

	// index par code postal pour lookups (solaire)
	postalEntriesByZipCode := make(map[string]PostalEntry)
	for _, e := range entries {
		// garde uniquement la première entrée par code postal (certains codes ont plusieurs communes)
		if _, exists := postalEntriesByZipCode[e.PostalCode]; !exists {
			postalEntriesByZipCode[e.PostalCode] = e
		}
	}
	fmt.Printf("Found %d unique postal codes\n", len(postalEntriesByZipCode))

	generateSolarCSV(ctx, db, postalEntriesByZipCode, *solarOnly)
	generateWindCSV(ctx, db, entries)

	fmt.Println("Successfully generated")
}

// télécharge le dataset jief/zipcode-belgium et construit la liste des entrées
func loadBelgianPostalData() ([]PostalEntry, error) {
	fmt.Println("Downloading postal code data...")

	resp, err := http.Get("https://raw.githubusercontent.com/jief/zipcode-belgium/master/zipcode-belgium.json")
	if err != nil {
		return nil, fmt.Errorf("failed to download postal data: %w", err)
	}
	defer resp.Body.Close()

	var records []zipcodeRecord
	if err := json.NewDecoder(resp.Body).Decode(&records); err != nil {
		return nil, fmt.Errorf("failed to parse postal data: %w", err)
	}

	entries := make([]PostalEntry, 0, len(records))
	for _, r := range records {
		// la province et la région ne sont pas présentes dans le dataset source
		// donc on les déduit à partir du code postal
		province, region := zipToProvince(r.Zip)
		// crash si un code postal n'est pas trouvé (ca doit pas arriver)
		if province == "" || region == "" {
			panic(fmt.Sprintf("postal code %s not found in dataset", r.Zip))
		}
		entries = append(entries, PostalEntry{
			PostalCode: r.Zip,
			PlaceName:  r.City,
			Province:   province,
			Region:     region,
			Lat:        r.Lat,
			Lon:        r.Lng,
		})
	}
	return entries, nil
}

// retourne la province et la région selon le code postal
func zipToProvince(zip string) (province, region string) {
	n, err := strconv.Atoi(strings.TrimSpace(zip))
	if err != nil {
		return "", ""
	}
	switch {
	case n >= 1000 && n <= 1299:
		return "Bruxelles-Capitale", "Bruxelles-Capitale"
	case n >= 1300 && n <= 1499:
		return "Brabant Wallon", "Wallonie"
	case (n >= 1500 && n <= 1999) || (n >= 3000 && n <= 3499):
		return "Brabant Flamand", "Flandre"
	case n >= 2000 && n <= 2999:
		return "Anvers", "Flandre"
	case n >= 3500 && n <= 3999:
		return "Limbourg", "Flandre"
	case n >= 4000 && n <= 4999:
		return "Liège", "Wallonie"
	case n >= 5000 && n <= 5999:
		return "Namur", "Wallonie"
	case (n >= 6000 && n <= 6599) || (n >= 7000 && n <= 7999):
		return "Hainaut", "Wallonie"
	case n >= 6600 && n <= 6999:
		return "Luxembourg", "Wallonie"
	case n >= 8000 && n <= 8999:
		return "Flandre Occidentale", "Flandre"
	case n >= 9000 && n <= 9999:
		return "Flandre Orientale", "Flandre"
	default:
		return "", ""
	}
}

// génère postal-codes-belgium.csv
// si solarOnly est true, seuls les codes postaux présents dans les tables solaires sont inclus
// sinon, tous les codes postaux belges du dataset de référence sont inclus
func generateSolarCSV(ctx context.Context, db *sql.DB, postalEntriesByZipCode map[string]PostalEntry, solarOnly bool) {
	fmt.Println("Generating postal-codes-belgium.csv...")

	file, err := os.Create("postal-codes-belgium.csv")
	if err != nil {
		log.Fatal("Error creating postal CSV: ", err)
	}
	defer file.Close()

	writer := csv.NewWriter(file)
	defer writer.Flush()

	writer.Write([]string{"ZipCode", "City", "Province", "Region", "Country", "Latitude", "Longitude"})

	if solarOnly {
		// on récupère les codes postaux uniques des deux tables solaires, en nettoyant les préfixes "CP-" et "ZC-"
		query := `
			SELECT DISTINCT REPLACE(REPLACE(ZipCode, 'ZC-', ''), 'CP-', '') AS ZipCode
			FROM (
				SELECT ZipCode FROM src.SOLARFORECASTING_SolarMeasure_Aggregated WHERE ZipCode IS NOT NULL
				UNION
				SELECT ZipCode FROM src.SOLARFORECASTING_SolarForecast_Aggregated WHERE ZipCode IS NOT NULL
			) t
		`
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			log.Fatal("Error querying solar zip codes: ", err.Error())
		}
		defer rows.Close()

		found, missing := 0, 0
		for rows.Next() {
			var zipCode string
			if err := rows.Scan(&zipCode); err != nil {
				log.Println("Error scanning row: ", err)
				continue
			}
			zipCode = strings.TrimSpace(zipCode)
			if zipCode == "" {
				continue
			}
			if entry, ok := postalEntriesByZipCode[zipCode]; ok {
				writer.Write([]string{
					zipCode,
					entry.PlaceName,
					entry.Province,
					entry.Region,
					"Belgique",
					strconv.FormatFloat(entry.Lat, 'f', 6, 64),
					strconv.FormatFloat(entry.Lon, 'f', 6, 64),
				})
				found++
			} else {
				// code postal present en base mais absent du dataset de reference
				log.Printf("Warning: postal code %s not found in dataset\n", zipCode)
				writer.Write([]string{zipCode, "", "", "", "Belgique", "", ""})
				missing++
			}
		}
		fmt.Printf("Postal CSV done (solar-only): %d found, %d missing\n", found, missing)
	} else {
		// tri par code postal pour un output déterministe
		zipCodes := make([]string, 0, len(postalEntriesByZipCode))
		for zip := range postalEntriesByZipCode {
			zipCodes = append(zipCodes, zip)
		}
		sort.Strings(zipCodes)

		for _, zip := range zipCodes {
			entry := postalEntriesByZipCode[zip]
			writer.Write([]string{
				zip,
				entry.PlaceName,
				entry.Province,
				entry.Region,
				"Belgique",
				strconv.FormatFloat(entry.Lat, 'f', 6, 64),
				strconv.FormatFloat(entry.Lon, 'f', 6, 64),
			})
		}
		fmt.Printf("Postal CSV done (all Belgium): %d entries written\n", len(zipCodes))
	}
}

// génère wind-coordinates-mapping.csv en joignant GeoLocation -> EnergyZone -> ActiveEnergyZoneInfo
func generateWindCSV(ctx context.Context, db *sql.DB, entries []PostalEntry) {
	fmt.Println("Generating wind-coordinates-mapping.csv...")

	// aezi.IsOffshore est en bit, on convertit en int
	query := `
		SELECT
			gl.Latitude,
			gl.Longitude,
			MAX(CAST(aezi.IsOffshore AS INT)) AS IsOffshore
		FROM src.FORECASTING_GeoLocation gl
		INNER JOIN src.FORECASTING_EnergyZone ez ON ez.GeoLocationId = gl.Id
		LEFT JOIN src.FORECASTING_ActiveEnergyZoneInfo aezi ON aezi.EnergyZoneId = ez.Id
		WHERE gl.Latitude IS NOT NULL AND gl.Longitude IS NOT NULL AND ez.Discriminator = 'Active'
		GROUP BY gl.Latitude, gl.Longitude
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		log.Fatal("Error querying wind coordinates: ", err.Error())
	}
	defer rows.Close()

	file, err := os.Create("wind-coordinates-mapping.csv")
	if err != nil {
		log.Fatal("Error creating wind CSV: ", err)
	}
	defer file.Close()

	writer := csv.NewWriter(file)
	defer writer.Flush()

	// colonnes
	writer.Write([]string{"Latitude", "Longitude", "ZipCode", "City", "Province", "Region", "Country"})

	onshore, offshore := 0, 0
	for rows.Next() {
		var lat, lon float64
		var isOffshore sql.NullInt64
		if err := rows.Scan(&lat, &lon, &isOffshore); err != nil {
			log.Println("Error scanning row: ", err)
			continue
		}

		// trouve le code postal le plus proche
		nearest, _ := findNearest(lat, lon, entries)
		// formattage des coordonnées (6 decimales)
		latStr := strconv.FormatFloat(lat, 'f', 6, 64)
		lonStr := strconv.FormatFloat(lon, 'f', 6, 64)

		// determine si c'est offshore
		isOff := false
		if isOffshore.Valid {
			isOff = isOffshore.Int64 == 1
		}

		if isOff {
			writer.Write([]string{latStr, lonStr, "N/A", "Offshore", "Offshore", "Offshore", "Belgique"})
			offshore++
			continue
		}

		writer.Write([]string{
			latStr, lonStr,
			nearest.PostalCode,
			nearest.PlaceName,
			nearest.Province,
			nearest.Region,
			"Belgique",
		})
		onshore++
	}
	fmt.Printf("Wind CSV done: %d onshore, %d offshore\n", onshore, offshore)
}

// parcourt toutes les entrées et retourne celle dont les coordonnées sont les plus proches
func findNearest(lat, lon float64, entries []PostalEntry) (PostalEntry, float64) {
	best := entries[0]
	bestDist := haversine(lat, lon, best.Lat, best.Lon)
	for _, e := range entries[1:] {
		d := haversine(lat, lon, e.Lat, e.Lon)
		if d < bestDist {
			bestDist = d
			best = e
		}
	}
	return best, bestDist
}

// calcule la distance en km entre deux points GPS
func haversine(lat1, lon1, lat2, lon2 float64) float64 {
	const R = 6371.0
	dLat := (lat2 - lat1) * math.Pi / 180
	dLon := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*math.Pi/180)*math.Cos(lat2*math.Pi/180)*
			math.Sin(dLon/2)*math.Sin(dLon/2)
	return R * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}
