package ui

import (
	"context"
	"fmt"
	"futcor_predict/downloader"
	"futcor_predict/models"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type predictionCache struct {
	Home      *models.Team
	Away      *models.Team
	Corners   *models.CornerPrediction
	BTTS      *models.BTTSPrediction
	Outcome   *models.OutcomePrediction
	Timestamp time.Time
}

type TeamSelector struct {
	entry      *widget.Entry
	select_    *widget.Select
	container  *fyne.Container
	onSelected func(team *models.Team)
}

type FyneUI struct {
	Predictor            *models.Predictor
	Window               fyne.Window
	App                  fyne.App
	DataDir              string
	MostrarAlertaPermiso bool

	homeSelector *TeamSelector
	awaySelector *TeamSelector

	// Labels de Córners
	homeExpectedText  *canvas.Text
	awayExpectedText  *canvas.Text
	totalExpectedText *canvas.Text
	over75Label       *canvas.Text
	over85Label       *canvas.Text
	over95Label       *canvas.Text
	over105Label      *canvas.Text
	overHintText      *canvas.Text

	// Labels de 1X2 y xG
	homeWinText *canvas.Text
	drawText    *canvas.Text
	awayWinText *canvas.Text
	homeOdds    *widget.Label
	drawOdds    *widget.Label
	awayOdds    *widget.Label
	homeXGLabel *widget.Label
	awayXGLabel *widget.Label

	// BTTS y Handicap
	bttsResult     *widget.Label
	handicapResult *widget.Label
	handicapEntry  *widget.Entry

	mu          sync.RWMutex
	currentHome *models.Team
	currentAway *models.Team

	calcCtx    context.Context
	calcCancel context.CancelFunc
	calcMu     sync.Mutex

	cache        *predictionCache
	cacheMu      sync.RWMutex
	playersMu    sync.RWMutex
	playersCache map[string][]downloader.PlayerXG90
}

func NewFyneUI(predictor *models.Predictor, dataDir string) *FyneUI {
	myApp := app.NewWithID("com.futcor.predictor")
	myApp.Settings().SetTheme(&DarkSoccerTheme{})
	myWindow := myApp.NewWindow("Futbol Predictor")
	myWindow.Resize(fyne.NewSize(400, 800)) // Tamaño vertical para móvil

	return &FyneUI{
		Predictor: predictor,
		App:       myApp,
		Window:    myWindow,
		DataDir:   dataDir,
	}
}

func (f *FyneUI) Run() {
	f.Window.SetContent(f.buildMainUI())
	// Comprobar si debemos mostrar el diálogo de permisoiso
	if f.MostrarAlertaPermiso {
		// Creamos el mensaje e
		mensaje := widget.NewLabel("Para descargar los datos de fútbol, ve a Ajustes > Aplicaciones > Futcor Predict > Permisos y activa 'Acceso a todos los archivos'.")
		mensaje.Wrapping = fyne.TextWrapWord

		dialog.ShowCustom("⚠️ Permiso Requerido", "Entendido",
			container.NewVBox(
				mensaje,
				widget.NewLabel("\nLuego reinicia la app."),
			),
			f.Window)
	}
	f.Window.ShowAndRun()
}

func (f *FyneUI) getTeams() (*models.Team, *models.Team) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.currentHome, f.currentAway
}

func (f *FyneUI) setTeams(home, away *models.Team) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentHome = home
	f.currentAway = away
}

// --- CONSTRUCCIÓN DE LA UI ---

func (f *FyneUI) buildMainUI() fyne.CanvasObject {
	f.homeSelector = f.createTeamSelector("Local", true)
	f.homeSelector.onSelected = func(t *models.Team) { f.onTeamSelected() }
	f.awaySelector = f.createTeamSelector("Visitante", false)
	f.awaySelector.onSelected = func(t *models.Team) { f.onTeamSelected() }

	headerCard := container.NewPadded(f.buildHeaderCard())

	tabs := container.NewAppTabs(
		container.NewTabItemWithIcon("1X2", theme.ConfirmIcon(), f.buildOutcomeTab()),
		container.NewTabItemWithIcon("Corners", theme.GridIcon(), f.buildCornersTab()),
		container.NewTabItemWithIcon("BTTS", theme.InfoIcon(), f.buildBTTSTab()),
		container.NewTabItemWithIcon("Handicap", theme.MenuIcon(), f.buildHandicapTab()),
	)
	tabs.SetTabLocation(container.TabLocationBottom)

	predBtn := widget.NewButtonWithIcon("Predicción", theme.DocumentCreateIcon(), func() {
		f.showMatchPredictionDialog()
	})
	predBtn.Importance = widget.HighImportance

	return container.NewBorder(headerCard, container.NewPadded(predBtn), nil, nil, tabs)
}

func (f *FyneUI) buildHeaderCard() fyne.CanvasObject {
	swapBtn := widget.NewButtonWithIcon("", theme.MediaFastForwardIcon(), func() {
		h := f.homeSelector.entry.Text
		a := f.awaySelector.entry.Text
		f.homeSelector.entry.SetText(a)
		f.awaySelector.entry.SetText(h)
		f.handleSearch()
	})

	selectorGrid := container.NewBorder(
		nil,
		nil,
		nil,
		nil,
		container.NewGridWithColumns(3,
			f.homeSelector.container,
			container.NewCenter(swapBtn),
			f.awaySelector.container,
		),
	)

	importBtn := widget.NewButtonWithIcon("Actualizar Data", theme.DownloadIcon(), func() {
		// 1. Mostrar diálogo de "Descargando..."
		progress := dialog.NewCustomWithoutButtons("Descargando...",
			widget.NewLabel("Obteniendo datos de Footiqo...\nEsto puede tardar un minuto."), f.Window)
		progress.Show()

		// 2. Ejecutar en un hilo aparte
		go func() {
			// Aquí llamamos a tu paquete
			err := downloader.DescargarTodo(f.DataDir)

			// 3. Actualizar la UI desde el hilo principal
			fyne.Do(func() {
				progress.Hide()
				if err != nil {
					dialog.ShowError(fmt.Errorf("Error en descarga: %v", err), f.Window)
				} else {
					dialog.ShowInformation("¡Éxito!", "Datos actualizados correctamente.\n\n(Reinicia la app para cargar los nuevos datos)", f.Window)
				}
			})
		}()
	})

	titleLabel := widget.NewLabelWithStyle("PARTIDO", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	titleWithIcon := container.NewHBox(widget.NewIcon(theme.SearchIcon()), titleLabel)
	headerTop := container.NewBorder(nil, nil, titleWithIcon, importBtn)

	content := container.NewPadded(container.NewVBox(
		headerTop,
		widget.NewSeparator(),
		selectorGrid,
	))

	return widget.NewCard("", "", content)
}

func (f *FyneUI) buildOutcomeTab() fyne.CanvasObject {
	f.homeWinText = canvas.NewText("0.0%", colorAccentGreen)
	f.homeWinText.TextSize = 32
	f.homeWinText.TextStyle = fyne.TextStyle{Bold: true}
	f.homeWinText.Alignment = fyne.TextAlignCenter

	f.drawText = canvas.NewText("0.0%", colorAccentGold)
	f.drawText.TextSize = 32
	f.drawText.TextStyle = fyne.TextStyle{Bold: true}
	f.drawText.Alignment = fyne.TextAlignCenter

	f.awayWinText = canvas.NewText("0.0%", colorAccentBlue)
	f.awayWinText.TextSize = 32
	f.awayWinText.TextStyle = fyne.TextStyle{Bold: true}
	f.awayWinText.Alignment = fyne.TextAlignCenter

	f.homeOdds = widget.NewLabelWithStyle("Cuota\n-", fyne.TextAlignCenter, fyne.TextStyle{})
	f.drawOdds = widget.NewLabelWithStyle("Cuota\n-", fyne.TextAlignCenter, fyne.TextStyle{})
	f.awayOdds = widget.NewLabelWithStyle("Cuota\n-", fyne.TextAlignCenter, fyne.TextStyle{})

	homeTitle := canvas.NewText("1 · LOCAL", colorTextPrimary)
	homeTitle.TextSize = 13
	homeTitle.TextStyle = fyne.TextStyle{Bold: true}
	homeTitle.Alignment = fyne.TextAlignCenter

	drawTitle := canvas.NewText("X · EMPATE", colorTextPrimary)
	drawTitle.TextSize = 13
	drawTitle.TextStyle = fyne.TextStyle{Bold: true}
	drawTitle.Alignment = fyne.TextAlignCenter

	awayTitle := canvas.NewText("2 · VISITANTE", colorTextPrimary)
	awayTitle.TextSize = 13
	awayTitle.TextStyle = fyne.TextStyle{Bold: true}
	awayTitle.Alignment = fyne.TextAlignCenter

	cardHome := widget.NewCard("", "", container.NewVBox(
		container.NewCenter(homeTitle),
		container.NewCenter(f.homeWinText),
		f.homeOdds,
	))
	cardDraw := widget.NewCard("", "", container.NewVBox(
		container.NewCenter(drawTitle),
		container.NewCenter(f.drawText),
		f.drawOdds,
	))
	cardAway := widget.NewCard("", "", container.NewVBox(
		container.NewCenter(awayTitle),
		container.NewCenter(f.awayWinText),
		f.awayOdds,
	))

	grid := container.NewGridWithColumns(3, cardHome, cardDraw, cardAway)

	f.homeXGLabel = widget.NewLabelWithStyle("Local\n0.00 xG", fyne.TextAlignCenter, fyne.TextStyle{})
	f.homeXGLabel.Wrapping = fyne.TextWrapWord
	f.awayXGLabel = widget.NewLabelWithStyle("Visitante\n0.00 xG", fyne.TextAlignCenter, fyne.TextStyle{})
	f.awayXGLabel.Wrapping = fyne.TextWrapWord

	xgTitle := widget.NewLabelWithStyle("GOLES ESPERADOS (xG)", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	xgCard := widget.NewCard("", "", container.NewPadded(container.NewVBox(
		xgTitle,
		widget.NewSeparator(),
		container.NewGridWithColumns(2, f.homeXGLabel, f.awayXGLabel),
	)))

	calcBtn := widget.NewButtonWithIcon("Calcular 1X2", theme.ViewRefreshIcon(), func() {
		f.updateOutcomeAsync()
	})
	calcBtn.Importance = widget.HighImportance

	content := container.NewPadded(container.NewVBox(
		grid,
		xgCard,
		widget.NewSeparator(),
		calcBtn,
	))

	return container.NewVScroll(content)
}

func (f *FyneUI) buildCornersTab() fyne.CanvasObject {
	f.homeExpectedText = canvas.NewText("0.00", colorTextPrimary)
	f.homeExpectedText.TextSize = 26
	f.homeExpectedText.TextStyle = fyne.TextStyle{Bold: true}
	f.homeExpectedText.Alignment = fyne.TextAlignCenter

	f.awayExpectedText = canvas.NewText("0.00", colorTextPrimary)
	f.awayExpectedText.TextSize = 26
	f.awayExpectedText.TextStyle = fyne.TextStyle{Bold: true}
	f.awayExpectedText.Alignment = fyne.TextAlignCenter

	f.totalExpectedText = canvas.NewText("0.00", colorTextPrimary)
	f.totalExpectedText.TextSize = 36
	f.totalExpectedText.TextStyle = fyne.TextStyle{Bold: true}
	f.totalExpectedText.Alignment = fyne.TextAlignCenter

	newOverText := func() *canvas.Text {
		t := canvas.NewText("-", colorTextPrimary)
		t.TextSize = 16
		t.TextStyle = fyne.TextStyle{Bold: true}
		t.Alignment = fyne.TextAlignCenter
		return t
	}
	f.over75Label = newOverText()
	f.over85Label = newOverText()
	f.over95Label = newOverText()
	f.over105Label = newOverText()

	f.overHintText = canvas.NewText("Selecciona dos equipos para calcular", colorTextPrimary)
	f.overHintText.TextSize = 13
	f.overHintText.TextStyle = fyne.TextStyle{Bold: true}
	f.overHintText.Alignment = fyne.TextAlignCenter

	homeTitle := widget.NewLabelWithStyle("LOCAL", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	homeSub := widget.NewLabelWithStyle("Corners esperados", fyne.TextAlignCenter, fyne.TextStyle{})
	homeSub.Wrapping = fyne.TextWrapWord

	awayTitle := widget.NewLabelWithStyle("VISITANTE", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	awaySub := widget.NewLabelWithStyle("Corners esperados", fyne.TextAlignCenter, fyne.TextStyle{})
	awaySub.Wrapping = fyne.TextWrapWord

	cardHome := widget.NewCard("", "", container.NewPadded(container.NewVBox(
		homeTitle,
		homeSub,
		container.NewCenter(f.homeExpectedText),
	)))
	cardAway := widget.NewCard("", "", container.NewPadded(container.NewVBox(
		awayTitle,
		awaySub,
		container.NewCenter(f.awayExpectedText),
	)))
	gridEquipos := container.NewGridWithColumns(2, cardHome, cardAway)

	totalTitle := widget.NewLabelWithStyle("TOTAL DEL PARTIDO", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	totalSub := widget.NewLabelWithStyle("Corners totales esperados", fyne.TextAlignCenter, fyne.TextStyle{})
	totalCard := widget.NewCard("", "", container.NewPadded(container.NewVBox(
		totalTitle,
		totalSub,
		container.NewCenter(f.totalExpectedText),
	)))

	overTitle := widget.NewLabelWithStyle("PROBABILIDAD OVER", fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	gridProbs := container.NewGridWithColumns(4,
		container.NewVBox(widget.NewLabelWithStyle("+7.5", fyne.TextAlignCenter, fyne.TextStyle{}), container.NewCenter(f.over75Label)),
		container.NewVBox(widget.NewLabelWithStyle("+8.5", fyne.TextAlignCenter, fyne.TextStyle{}), container.NewCenter(f.over85Label)),
		container.NewVBox(widget.NewLabelWithStyle("+9.5", fyne.TextAlignCenter, fyne.TextStyle{}), container.NewCenter(f.over95Label)),
		container.NewVBox(widget.NewLabelWithStyle("+10.5", fyne.TextAlignCenter, fyne.TextStyle{}), container.NewCenter(f.over105Label)),
	)
	overCard := widget.NewCard("", "", container.NewPadded(container.NewVBox(
		overTitle,
		widget.NewSeparator(),
		gridProbs,
		widget.NewSeparator(),
		container.NewCenter(f.overHintText),
	)))

	calcBtn := widget.NewButtonWithIcon("Calcular", theme.ViewRefreshIcon(), func() {
		f.updateCornersAsync()
	})
	calcBtn.Importance = widget.HighImportance

	content := container.NewPadded(container.NewVBox(
		gridEquipos,
		totalCard,
		overCard,
		widget.NewSeparator(),
		calcBtn,
	))

	return container.NewVScroll(content)
}

func (f *FyneUI) buildBTTSTab() fyne.CanvasObject {
	f.bttsResult = widget.NewLabel("Selecciona equipos para predecir BTTS")
	f.bttsResult.Wrapping = fyne.TextWrapWord

	resultCard := widget.NewCard(
		"AMBOS MARCAN (BTTS)",
		"Probabilidad y cuotas justas",
		container.NewPadded(f.bttsResult),
	)

	calcBtn := widget.NewButtonWithIcon("Calcular BTTS", theme.ViewRefreshIcon(), func() {
		f.updateBTTSAsync()
	})
	calcBtn.Importance = widget.HighImportance

	bottomBar := container.NewPadded(container.NewVBox(
		widget.NewSeparator(),
		calcBtn,
	))

	return container.NewBorder(
		nil,
		bottomBar,
		nil,
		nil,
		container.NewVScroll(container.NewPadded(resultCard)),
	)
}

func (f *FyneUI) buildHandicapTab() fyne.CanvasObject {
	f.handicapResult = widget.NewLabel("Selecciona equipos para predecir Handicap")
	f.handicapResult.Wrapping = fyne.TextWrapWord
	f.handicapEntry = widget.NewEntry()
	f.handicapEntry.SetText("-0.5")

	topInput := container.NewPadded(container.NewVBox(
		widget.NewLabelWithStyle("Handicap Asiático:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		f.handicapEntry,
	))

	resultCard := widget.NewCard(
		"HANDICAP",
		"Probabilidad de cobertura",
		container.NewPadded(f.handicapResult),
	)

	calcBtn := widget.NewButtonWithIcon("Calcular Handicap", theme.ViewRefreshIcon(), func() {
		h, _ := strconv.ParseFloat(f.handicapEntry.Text, 64)
		f.updateHandicapAsync(h)
	})
	calcBtn.Importance = widget.HighImportance

	bottomBar := container.NewPadded(container.NewVBox(
		widget.NewSeparator(),
		calcBtn,
	))

	return container.NewBorder(
		topInput,
		bottomBar,
		nil,
		nil,
		container.NewVScroll(container.NewPadded(resultCard)),
	)
}

// --- LÓGICA DE SELECCIÓN Y CÁLCULOS ---

func (f *FyneUI) createTeamSelector(placeholder string, isHome bool) *TeamSelector {
	ts := &TeamSelector{}
	ts.entry = widget.NewEntry()
	ts.entry.SetPlaceHolder(placeholder)
	ts.select_ = widget.NewSelect([]string{}, func(selected string) {
		if selected == "" {
			return
		}
		for _, team := range f.Predictor.Teams {
			if team.Name == selected {
				ts.entry.SetText(selected)
				if isHome {
					f.setTeams(team, f.currentAway)
				} else {
					f.setTeams(f.currentHome, team)
				}
				ts.onSelected(team)
				break
			}
		}
		ts.select_.ClearSelected()
		ts.select_.Options = []string{}
		ts.select_.Refresh()
		ts.select_.Hide()
	})
	ts.select_.Hide()
	ts.container = container.NewVBox(ts.entry, ts.select_)

	var lastSearch string
	ts.entry.OnChanged = func(text string) {
		if len(text) < 2 {
			ts.select_.Hide()
			ts.select_.Options = []string{}
			return
		}
		if text == lastSearch {
			return
		}
		lastSearch = text
		var matches []string
		for _, team := range f.Predictor.Teams {
			if strings.Contains(strings.ToLower(team.Name), strings.ToLower(text)) {
				matches = append(matches, team.Name)
			}
		}
		if len(matches) > 0 {
			ts.select_.Options = matches
			ts.select_.Refresh()
			ts.select_.Show()
		} else {
			ts.select_.Hide()
		}
	}
	return ts
}

func (f *FyneUI) onTeamSelected() {
	home, away := f.getTeams()
	if home != nil && away != nil && home.Name != away.Name {
		f.updateOutcomeAsync()
		f.updateCornersAsync()
		f.updateBTTSAsync()
	}
}

func (f *FyneUI) handleSearch() {
	homeText, awayText := f.homeSelector.entry.Text, f.awaySelector.entry.Text
	if homeText == "" || awayText == "" {
		return
	}
	var home, away *models.Team
	for _, team := range f.Predictor.Teams {
		if strings.EqualFold(team.Name, homeText) {
			home = team
		}
		if strings.EqualFold(team.Name, awayText) {
			away = team
		}
	}
	if home != nil && away != nil {
		f.setTeams(home, away)
		f.onTeamSelected()
	}
}

func (f *FyneUI) updateOutcomeAsync() {
	home, away := f.getTeams()
	if home == nil || away == nil {
		return
	}
	go func() {
		outcome := f.Predictor.PredictOutcome(home, away)
		fyne.Do(func() {
			f.homeWinText.Text = fmt.Sprintf("%.1f%%", outcome.HomeWinProb*100)
			f.drawText.Text = fmt.Sprintf("%.1f%%", outcome.DrawProb*100)
			f.awayWinText.Text = fmt.Sprintf("%.1f%%", outcome.AwayWinProb*100)
			f.homeWinText.Refresh()
			f.drawText.Refresh()
			f.awayWinText.Refresh()

			f.homeOdds.SetText(fmt.Sprintf("Cuota\n%.2f", outcome.HomeOdds))
			f.drawOdds.SetText(fmt.Sprintf("Cuota\n%.2f", outcome.DrawOdds))
			f.awayOdds.SetText(fmt.Sprintf("Cuota\n%.2f", outcome.AwayOdds))

			f.homeXGLabel.SetText(fmt.Sprintf("%s\n%.2f xG", home.Name, outcome.HomeExpectedGoals))
			f.awayXGLabel.SetText(fmt.Sprintf("%s\n%.2f xG", away.Name, outcome.AwayExpectedGoals))
		})
	}()
}

func (f *FyneUI) updateCornersAsync() {
	home, away := f.getTeams()
	if home == nil || away == nil {
		return
	}
	go func() {
		pred := f.Predictor.CalculateCornerExpectation(home, away)
		fyne.Do(func() {
			f.displayCornersResult(pred, home, away)
		})
	}()
}

func (f *FyneUI) displayCornersResult(pred *models.CornerPrediction, home, away *models.Team) {
	f.homeExpectedText.Text = fmt.Sprintf("%.2f", pred.HomeExpected)
	f.awayExpectedText.Text = fmt.Sprintf("%.2f", pred.AwayExpected)
	f.totalExpectedText.Text = fmt.Sprintf("%.2f", pred.TotalExpected)

	if pred.TotalExpected > 10.5 {
		f.totalExpectedText.Color = colorAccentGreen
	} else {
		f.totalExpectedText.Color = colorTextPrimary
	}

	f.homeExpectedText.Refresh()
	f.awayExpectedText.Refresh()
	f.totalExpectedText.Refresh()

	setOverStyle := func(lbl *canvas.Text, prob float64) {
		lbl.Text = fmt.Sprintf("%.1f%%", prob*100)
		switch {
		case prob >= 0.80:
			lbl.Color = colorAccentGreen
		case prob >= 0.70:
			lbl.Color = colorAccentGold
		default:
			lbl.Color = colorTextPrimary
		}
		lbl.Refresh()
	}

	setOverStyle(f.over75Label, pred.Over75)
	setOverStyle(f.over85Label, pred.Over85)
	setOverStyle(f.over95Label, pred.Over95)
	setOverStyle(f.over105Label, pred.Over105)

	// Mostrar la línea más alta con >= 80% de probabilidad
	switch {
	case pred.Over105 >= 0.80:
		f.overHintText.Text = fmt.Sprintf("✔ Muy probable: +10.5 córners (%.1f%%)", pred.Over105*100)
		f.overHintText.Color = colorAccentGreen
	case pred.Over95 >= 0.80:
		f.overHintText.Text = fmt.Sprintf("✔ Muy probable: +9.5 córners (%.1f%%)", pred.Over95*100)
		f.overHintText.Color = colorAccentGreen
	case pred.Over85 >= 0.80:
		f.overHintText.Text = fmt.Sprintf("✔ Muy probable: +8.5 córners (%.1f%%)", pred.Over85*100)
		f.overHintText.Color = colorAccentGreen
	case pred.Over75 >= 0.80:
		f.overHintText.Text = fmt.Sprintf("✔ Muy probable: +7.5 córners (%.1f%%)", pred.Over75*100)
		f.overHintText.Color = colorAccentGreen
	case pred.Over75 >= 0.70:
		f.overHintText.Text = fmt.Sprintf("Probabilidad moderada: +7.5 córners (%.1f%%)", pred.Over75*100)
		f.overHintText.Color = colorAccentGold
	default:
		f.overHintText.Text = "Sin línea Over de alta confianza (<70%)"
		f.overHintText.Color = colorTextPrimary
	}
	f.overHintText.Refresh()
}

func (f *FyneUI) updateBTTSAsync() {
	home, away := f.getTeams()
	if home == nil || away == nil {
		return
	}
	go func() {
		pred := f.Predictor.CalculateBTTSProbability(home, away)
		fyne.Do(func() {
			f.bttsResult.SetText(fmt.Sprintf("Probabilidad BTTS: %.1f%%\nCuota SÍ: %.2f\nCuota NO: %.2f", pred.Probability*100, pred.YesOdds, 1/(1-pred.Probability)))
		})
	}()
}

func (f *FyneUI) updateHandicapAsync(h float64) {
	home, away := f.getTeams()
	if home == nil || away == nil {
		return
	}
	go func() {
		pred := f.Predictor.CalculateHandicap(home, away, h)
		fyne.Do(func() {
			f.handicapResult.SetText(fmt.Sprintf("Local cubre: %.1f%%\nVisitante cubre: %.1f%%\nDiferencia: %.2f", pred.HomeProb*100, pred.AwayProb*100, pred.ExpectedValue))
		})
	}()
}

func (f *FyneUI) showMatchPredictionDialog() {
	home, away := f.getTeams()
	if home == nil || away == nil {
		dialog.ShowInformation("Faltan equipos", "Selecciona primero el equipo Local y el Visitante.", f.Window)
		return
	}

	progress := dialog.NewCustomWithoutButtons("Generando predicción...",
		widget.NewLabel("Calculando mercado, xG y jugadores..."), f.Window)
	progress.Show()

	go func() {
		outcome := f.Predictor.PredictOutcome(home, away)
		corners := f.Predictor.CalculateCornerExpectation(home, away)
		btts := f.Predictor.CalculateBTTSProbability(home, away)
		scorers := f.topMatchScorers(home, away, outcome)

		summary := formatMatchPrediction(home, away, outcome, corners, btts, scorers)

		fyne.Do(func() {
			progress.Hide()

			entry := widget.NewMultiLineEntry()
			entry.SetText(summary)
			entry.Wrapping = fyne.TextWrapWord
			entry.SetMinRowsVisible(9)

			var copyBtn *widget.Button
			copyBtn = widget.NewButtonWithIcon("Copiar", theme.ContentCopyIcon(), func() {
				f.App.Clipboard().SetContent(entry.Text)
				copyBtn.SetText("¡Copiado!")
			})
			copyBtn.Importance = widget.HighImportance

			content := container.NewBorder(
				nil,
				container.NewPadded(copyBtn),
				nil,
				nil,
				container.NewVScroll(entry),
			)

			d := dialog.NewCustom("Predicción", "Cerrar", content, f.Window)
			d.Resize(fyne.NewSize(360, 420))
			d.Show()
		})
	}()
}

func formatMatchPrediction(
	home, away *models.Team,
	outcome *models.OutcomePrediction,
	corners *models.CornerPrediction,
	btts *models.BTTSPrediction,
	scorers []downloader.GoalPrediction,
) string {
	var sb strings.Builder
	sb.WriteString("Predicción\n\n")
	sb.WriteString(fmt.Sprintf("%s vs %s\n", home.Name, away.Name))

	// 1. Córners: elegir línea más alta con >= 80%, si no indicar la base +7.5
	switch {
	case corners.Over105 >= 0.80:
		sb.WriteString(fmt.Sprintf("✅ Córners +10.5 - %.0f%% de probabilidad\n", corners.Over105*100))
	case corners.Over95 >= 0.80:
		sb.WriteString(fmt.Sprintf("✅ Córners +9.5 - %.0f%% de probabilidad\n", corners.Over95*100))
	case corners.Over85 >= 0.80:
		sb.WriteString(fmt.Sprintf("✅ Córners +8.5 - %.0f%% de probabilidad\n", corners.Over85*100))
	case corners.Over75 >= 0.80:
		sb.WriteString(fmt.Sprintf("✅ Córners +7.5 - %.0f%% de probabilidad\n", corners.Over75*100))
	default:
		sb.WriteString(fmt.Sprintf("⚠️ Córners +7.5 - %.0f%% de probabilidad\n", corners.Over75*100))
	}

	// 2. Ambos equipos marcan (BTTS)
	bttsPct := btts.Probability * 100
	switch {
	case btts.Probability >= 0.55:
		sb.WriteString(fmt.Sprintf("✅ Ambos equipos marcan Sí ✓ - %.0f%%\n", bttsPct))
	case btts.Probability <= 0.45:
		sb.WriteString(fmt.Sprintf("✅ Ambos equipos marcan No ✓ - %.0f%%\n", (1.0-btts.Probability)*100))
	default:
		sb.WriteString(fmt.Sprintf("⚠️ Ambos equipos marcan (parejo) - %.0f%%\n", bttsPct))
	}

	// 3. Goles esperados xG y líneas Binomial Negativa
	totalXG := outcome.HomeExpectedGoals + outcome.AwayExpectedGoals
	switch {
	case outcome.Over25Prob >= 0.55:
		sb.WriteString(fmt.Sprintf("✅ Goles +2.5 - %.0f%% (%.2f xG)\n", outcome.Over25Prob*100, totalXG))
	case outcome.Over15Prob >= 0.72:
		sb.WriteString(fmt.Sprintf("✅ Goles +1.5 - %.0f%% (%.2f xG)\n", outcome.Over15Prob*100, totalXG))
	default:
		sb.WriteString(fmt.Sprintf("⚠️ Goles esperados %.2f xG (+2.5: %.0f%%)\n", totalXG, outcome.Over25Prob*100))
	}

	// 4. Top 2 jugadores probables a anotar gol (indicando su club)
	if len(scorers) == 0 {
		sb.WriteString("⚠️ Jugadores xG/90: sin datos cargados\n")
	} else {
		for _, s := range scorers {
			sb.WriteString(fmt.Sprintf("✅ %s (%s) anota gol (%.0f%%)\n", s.PlayerName, s.TeamName, s.GoalPercent))
		}
	}

	return strings.TrimSpace(sb.String())
}

func (f *FyneUI) topMatchScorers(home, away *models.Team, outcome *models.OutcomePrediction) []downloader.GoalPrediction {
	leagueAvg := 1.35
	if strings.EqualFold(home.Competition, "Champions") && strings.EqualFold(away.Competition, "Champions") {
		leagueAvg = 1.50
	}

	var all []downloader.GoalPrediction
	collect := func(team *models.Team, teamXG float64) {
		pool, err := f.getPlayersForTeam(team)
		if err != nil {
			return
		}
		for _, p := range downloader.FilterPlayersByTeam(pool, team.Name) {
			pred := downloader.PredictGoal(p, &downloader.MatchContext{
				TeamExpectedGoals: teamXG,
				LeagueAvgTeamXG:   leagueAvg,
			})
			all = append(all, pred)
		}
	}

	collect(home, outcome.HomeExpectedGoals)
	collect(away, outcome.AwayExpectedGoals)

	sort.Slice(all, func(i, j int) bool {
		return all[i].GoalProbability > all[j].GoalProbability
	})

	if len(all) > 2 {
		return all[:2]
	}
	return all
}

func (f *FyneUI) getPlayersForTeam(team *models.Team) ([]downloader.PlayerXG90, error) {
	// Configura LeagueID y SeasonID según la URL actual de FotMob para esa competición
	leagueConfigs := map[string]downloader.FetchOptions{
		"Champions":   {LeagueID: 42},
		"LaLiga":      {LeagueID: 87},
		"Premier":     {LeagueID: 47},
		"Bundesliga":  {LeagueID: 54},
		"SerieA":      {LeagueID: 55},
		"Ligue1":      {LeagueID: 53},
		"Liga MX":     {LeagueID: 230},
		"Brasileirao": {LeagueID: 268},
	}

	key := team.League
	if strings.EqualFold(team.Competition, "Champions") || strings.EqualFold(team.League, "Champions") {
		key = "Champions"
	}

	opts, ok := leagueConfigs[key]
	if !ok || opts.LeagueID <= 0 {
		return nil, fmt.Errorf("LeagueID no configurado para %s", key)
	}

	f.playersMu.RLock()
	cached, exists := f.playersCache[key]

	f.playersMu.RUnlock()
	if exists {
		return cached, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	players, err := downloader.FetchPlayersXG90(ctx, nil, opts)
	if err != nil {
		return nil, err
	}

	f.playersMu.Lock()
	if f.playersCache == nil {
		f.playersCache = make(map[string][]downloader.PlayerXG90)
	}
	f.playersCache[key] = players
	f.playersMu.Unlock()

	return players, nil
}
