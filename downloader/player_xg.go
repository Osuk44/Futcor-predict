package downloader

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHTTPTimeout    = 15 * time.Second
	maxFotMobResponseSize = 10 << 20 // 10 MiB
	DefaultMinMinutesXG90 = 270.0    // ~3 partidos completos para evitar ruido de suplentes
	DefaultMinMatchesXG90 = 3
)

// PlayerXG90 representa la estadística de xG por 90 minutos de un jugador.
type PlayerXG90 struct {
	PlayerID        int     `json:"id"`
	Name            string  `json:"name"`
	TeamName        string  `json:"teamName"`
	TeamID          int     `json:"teamId"`
	XGPer90         float64 `json:"xgPer90"`
	MinutesPlayed   float64 `json:"minutesPlayed"`
	MatchesPlayed   int     `json:"matchesPlayed"`
	ExpectedMinutes float64 `json:"expectedMinutes"` // Default 90.0 si es 0
}

// MatchContext escala lambda según el volumen ofensivo esperado del equipo en el partido.
type MatchContext struct {
	TeamExpectedGoals float64 // outcome.HomeExpectedGoals o outcome.AwayExpectedGoals
	LeagueAvgTeamXG   float64 // 1.50 para Champions, ~1.35 para ligas domésticas
}

// GoalPrediction contiene el resultado para "Jugador marca en este partido".
type GoalPrediction struct {
	PlayerName      string
	TeamName        string
	BaseLambda      float64
	AdjustedLambda  float64
	GoalProbability float64 // 0.0 a 1.0
	GoalPercent     float64 // 0.0 a 100.0
	FairDecimalOdds float64
}

// FetchOptions configura la descarga. Solo LeagueID es obligatorio; SeasonID se auto-detecta si es 0.
type FetchOptions struct {
	LeagueID   int
	SeasonID   int     // Opcional: si es 0 se obtiene automático de FotMob
	Slug       string  // Opcional
	BuildID    string  // Opcional (sin uso si se usa data.fotmob.com)
	MinMinutes float64 // Si <= 0 usa DefaultMinMinutesXG90 (270 min)
	MinMatches int     // Fallback si FotMob no reporta minutos (default 3)
}

// --- Estructuras flexibles para decodificar FotMob (__NEXT_DATA__ y data.fotmob.com) ---

type fotmobRootPayload struct {
	Props struct {
		PageProps *fotmobPageProps `json:"pageProps"`
	} `json:"props"`
	PageProps *fotmobPageProps `json:"pageProps"`
	TopLists  []fotmobTopList  `json:"TopLists"`
}

type fotmobPageProps struct {
	Stats struct {
		Players []fotmobStatSummary `json:"players"`
	} `json:"stats"`
	Data struct {
		StatsData []fotmobStatBlockOrEntry `json:"statsData"`
	} `json:"data"`
}

type fotmobStatSummary struct {
	Name        string `json:"name"`
	FetchAllURL string `json:"fetchAllUrl"`
}

type fotmobTopList struct {
	StatName string                   `json:"StatName"`
	StatList []fotmobStatBlockOrEntry `json:"StatList"`
}

type fotmobStatBlockOrEntry struct {
	Title    string                   `json:"title"`
	TopLists []fotmobStatBlockOrEntry `json:"TopLists"`
	StatList []fotmobStatBlockOrEntry `json:"StatList"`

	ID              int        `json:"id"`
	ParticipantID   int        `json:"ParticipantId"`
	Name            string     `json:"name"`
	ParticipantName string     `json:"ParticipantName"`
	TeamName        string     `json:"TeamName"`
	TeamID          int        `json:"TeamId"`
	StatValue       *flexFloat `json:"StatValue"`
	SubStatValue    *flexFloat `json:"SubStatValue"`
	MinutesPlayed   flexFloat  `json:"MinutesPlayed"`
	MatchesPlayed   int        `json:"MatchesPlayed"`
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	var num float64
	if err := json.Unmarshal(data, &num); err == nil {
		*f = flexFloat(num)
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return err
		}
		*f = flexFloat(v)
		return nil
	}
	var box struct {
		Value flexFloat `json:"value"`
	}
	if err := json.Unmarshal(data, &box); err == nil {
		*f = box.Value
		return nil
	}
	return fmt.Errorf("valor numérico de FotMob no soportado: %s", s)
}

// FetchPlayersXG90 descarga y filtra expected_goals_per_90 desde FotMob (auto-detecta SeasonID si es 0).
func FetchPlayersXG90(ctx context.Context, client *http.Client, opts FetchOptions) ([]PlayerXG90, error) {
	if opts.LeagueID <= 0 {
		return nil, fmt.Errorf("leagueID debe ser mayor a 0")
	}
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}

	minMinutes := opts.MinMinutes
	if minMinutes <= 0 {
		minMinutes = DefaultMinMinutesXG90
	}
	minMatches := opts.MinMatches
	if minMatches <= 0 {
		minMatches = DefaultMinMatchesXG90
	}

	statsJSONURL := ""
	if opts.SeasonID > 0 {
		statsJSONURL = fmt.Sprintf(
			"https://data.fotmob.com/stats/%d/season/%d/expected_goals_per_90.json",
			opts.LeagueID, opts.SeasonID,
		)
	} else {
		var err error
		statsJSONURL, err = resolveFotMobXG90URL(ctx, client, opts.LeagueID)
		if err != nil {
			return nil, err
		}
	}

	jsonBytes, err := fetchFotMobBytes(ctx, client, statsJSONURL, false)
	if err != nil {
		return nil, err
	}

	entries, err := decodeFotMobPlayersJSON(jsonBytes)
	if err != nil {
		return nil, err
	}

	result := make([]PlayerXG90, 0, len(entries))
	for _, item := range entries {
		var xg90 float64
		if item.StatValue != nil {
			xg90 = float64(*item.StatValue)
		}
		if xg90 <= 0 || math.IsNaN(xg90) || math.IsInf(xg90, 0) {
			continue
		}

		mins := float64(item.MinutesPlayed)
		if mins > 0 && mins < minMinutes {
			continue
		}
		if mins == 0 && item.MatchesPlayed > 0 && item.MatchesPlayed < minMatches {
			continue
		}

		playerID := item.ID
		if playerID == 0 {
			playerID = item.ParticipantID
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			name = strings.TrimSpace(item.ParticipantName)
		}
		if name == "" {
			continue
		}
		expMins := 90.0
		if mins > 0 && item.MatchesPlayed > 0 {
			expMins = clampXG(mins/float64(item.MatchesPlayed), 25.0, 90.0)
		}

		result = append(result, PlayerXG90{
			PlayerID:        playerID,
			Name:            name,
			TeamName:        strings.TrimSpace(item.TeamName),
			TeamID:          item.TeamID,
			XGPer90:         xg90,
			MinutesPlayed:   mins,
			MatchesPlayed:   item.MatchesPlayed,
			ExpectedMinutes: expMins,
		})
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].XGPer90 > result[j].XGPer90
	})

	return result, nil
}

func resolveFotMobXG90URL(ctx context.Context, client *http.Client, leagueID int) (string, error) {
	pageURL := fmt.Sprintf("https://www.fotmob.com/es-419/leagues/%d/stats", leagueID)
	htmlBytes, err := fetchFotMobBytes(ctx, client, pageURL, true)
	if err != nil {
		return "", err
	}
	nextBytes, err := extractNextDataJSON(string(htmlBytes))
	if err != nil {
		return "", err
	}

	var root fotmobRootPayload
	if err := json.Unmarshal(nextBytes, &root); err != nil {
		return "", fmt.Errorf("error decodificando __NEXT_DATA__: %w", err)
	}
	pp := root.PageProps
	if pp == nil {
		pp = root.Props.PageProps
	}
	if pp == nil {
		return "", fmt.Errorf("respuesta de FotMob sin pageProps")
	}

	// 1. Buscar URL directa de expected_goals_per_90 si viene listada
	for _, s := range pp.Stats.Players {
		if strings.EqualFold(strings.TrimSpace(s.Name), "expected_goals_per_90") && s.FetchAllURL != "" {
			return s.FetchAllURL, nil
		}
	}

	// 2. Extraer SeasonID desde cualquier fetchAllUrl (ej: .../season/36781/goals.json)
	for _, s := range pp.Stats.Players {
		if seasonID := extractSeasonIDFromURL(s.FetchAllURL); seasonID > 0 {
			return fmt.Sprintf("https://data.fotmob.com/stats/%d/season/%d/expected_goals_per_90.json", leagueID, seasonID), nil
		}
	}

	return "", fmt.Errorf("no se pudo determinar SeasonID vigente para leagueID=%d", leagueID)
}

func extractSeasonIDFromURL(u string) int {
	const marker = "/season/"
	idx := strings.Index(u, marker)
	if idx < 0 {
		return 0
	}
	rest := u[idx+len(marker):]
	slash := strings.Index(rest, "/")
	if slash > 0 {
		rest = rest[:slash]
	}
	id, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func decodeFotMobPlayersJSON(jsonBytes []byte) ([]fotmobStatBlockOrEntry, error) {
	var root fotmobRootPayload
	if err := json.Unmarshal(jsonBytes, &root); err == nil {
		if len(root.TopLists) > 0 {
			var out []fotmobStatBlockOrEntry
			for _, tl := range root.TopLists {
				out = append(out, tl.StatList...)
			}
			if len(out) > 0 {
				return out, nil
			}
		}
		pp := root.PageProps
		if pp == nil {
			pp = root.Props.PageProps
		}
		if pp != nil && len(pp.Data.StatsData) > 0 {
			return flattenStatEntries(pp.Data.StatsData), nil
		}
	}

	var topLists []fotmobTopList
	if err := json.Unmarshal(jsonBytes, &topLists); err == nil && len(topLists) > 0 {
		var out []fotmobStatBlockOrEntry
		for _, tl := range topLists {
			out = append(out, tl.StatList...)
		}
		return out, nil
	}

	return nil, fmt.Errorf("formato JSON de FotMob no reconocido")
}

func fetchFotMobBytes(ctx context.Context, client *http.Client, url string, acceptHTML bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	if acceptHTML {
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	} else {
		req.Header.Set("Accept", "application/json, text/plain, */*")
	}
	req.Header.Set("Accept-Language", "es-419,es;q=0.9,en;q=0.8")
	req.Header.Set("Referer", "https://www.fotmob.com/")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fotmob devolvió HTTP %d para %s", resp.StatusCode, url)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFotMobResponseSize))
	if err != nil {
		return nil, fmt.Errorf("error leyendo respuesta de FotMob: %w", err)
	}
	return body, nil
}

func extractNextDataJSON(html string) ([]byte, error) {
	const marker = `id="__NEXT_DATA__"`
	idx := strings.Index(html, marker)
	if idx < 0 {
		return nil, fmt.Errorf("no se encontró __NEXT_DATA__ en la página de FotMob")
	}
	rest := html[idx:]
	startRel := strings.Index(rest, ">")
	if startRel < 0 {
		return nil, fmt.Errorf("etiqueta __NEXT_DATA__ malformada")
	}
	content := rest[startRel+1:]
	endRel := strings.Index(content, "</script>")
	if endRel < 0 {
		return nil, fmt.Errorf("cierre </script> de __NEXT_DATA__ no encontrado")
	}
	raw := strings.TrimSpace(content[:endRel])
	if raw == "" {
		return nil, fmt.Errorf("__NEXT_DATA__ vacío")
	}
	return []byte(raw), nil
}

func flattenStatEntries(blocks []fotmobStatBlockOrEntry) []fotmobStatBlockOrEntry {
	out := make([]fotmobStatBlockOrEntry, 0, len(blocks))
	for _, b := range blocks {
		if len(b.StatList) > 0 {
			out = append(out, b.StatList...)
			continue
		}
		if len(b.TopLists) > 0 {
			if b.Title == "" || strings.Contains(strings.ToLower(b.Title), "expected_goals_per_90") || strings.Contains(strings.ToLower(b.Title), "xg") {
				out = append(out, b.TopLists...)
			}
			continue
		}
		out = append(out, b)
	}
	return out
}

var fotmobTeamAliases = map[string]string{
	"manchester utd":    "manchester united",
	"nottingham":        "nottingham forest",
	"psg":               "paris saint germain",
	"atl madrid":        "atletico madrid",
	"bayern munich":     "bayern munchen",
	"b monchengladbach": "borussia monchengladbach",
	"dortmund":          "borussia dortmund",
	"ath bilbao":        "athletic club",
	"betis":             "real betis",
	"club brugge kv":    "club brugge",
	"inter":             "inter",
	"ac milan":          "milan",
	"wolves":            "wolverhampton wanderers",
	"west ham":          "west ham united",
	"newcastle":         "newcastle united",
	"tottenham":         "tottenham hotspur",
	"ipswich":           "ipswich town",
	"leeds":             "leeds united",
	"leicester":         "leicester city",
	"brighton":          "brighton and hove albion",
	"fc koln":           "1 fc koln",
	"dep a coruna":      "deportivo la coruna",
	"monaco":            "as monaco",
	"lyon":              "olympique lyonnais",
	"marseille":         "olympique marseille",
}

func normalizeFotMobTeam(name string) string {
	r := strings.NewReplacer(
		"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n",
		"ä", "a", "ö", "o", "ç", "c", ".", " ", "-", " ", "_", " ", "'", "",
	)
	norm := strings.Join(strings.Fields(r.Replace(strings.ToLower(strings.TrimSpace(name)))), " ")
	if alias, ok := fotmobTeamAliases[norm]; ok {
		return alias
	}
	return norm
}

// FilterPlayersByTeam devuelve los jugadores cuyo TeamName coincide con el equipo buscado.
func FilterPlayersByTeam(players []PlayerXG90, teamName string) []PlayerXG90 {
	target := normalizeFotMobTeam(teamName)
	if target == "" {
		return nil
	}
	var out []PlayerXG90
	for _, p := range players {
		cand := normalizeFotMobTeam(p.TeamName)
		if cand == "" {
			continue
		}
		if cand == target {
			out = append(out, p)
			continue
		}
		if len(target) >= 6 && len(cand) >= 6 && (strings.Contains(cand, target) || strings.Contains(target, cand)) {
			out = append(out, p)
		}
	}
	return out
}

// PredictGoal calcula P(G >= 1) = 1 - exp(-lambda) ajustado al xG esperado del equipo en el partido.
func PredictGoal(p PlayerXG90, match *MatchContext) GoalPrediction {
	if p.XGPer90 <= 0 {
		return GoalPrediction{
			PlayerName: p.Name,
			TeamName:   p.TeamName,
		}
	}

	expMins := p.ExpectedMinutes
	if expMins <= 0 {
		expMins = 90.0
	}
	expMins = clampXG(expMins, 1.0, 120.0)

	baseLambda := p.XGPer90 * (expMins / 90.0)
	adjLambda := baseLambda

	if match != nil && match.TeamExpectedGoals > 0 {
		leagueAvg := match.LeagueAvgTeamXG
		if leagueAvg <= 0 {
			leagueAvg = 1.35
		}
		factor := clampXG(match.TeamExpectedGoals/leagueAvg, 0.65, 1.50)
		adjLambda = baseLambda * factor
	}

	adjLambda = clampXG(adjLambda, 0.005, 2.50)
	prob := clampXG(1.0-math.Exp(-adjLambda), 0.001, 0.99)

	return GoalPrediction{
		PlayerName:      p.Name,
		TeamName:        p.TeamName,
		BaseLambda:      baseLambda,
		AdjustedLambda:  adjLambda,
		GoalProbability: prob,
		GoalPercent:     prob * 100.0,
		FairDecimalOdds: 1.0 / prob,
	}
}

func clampXG(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
