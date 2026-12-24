package main

import (
	"embed"
	"fmt"
	"github.com/dtrunk90/switch-library-manager-web/internal/packaged"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/web"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

//go:embed resources/static
//go:embed node_modules/bootstrap-icons/font/fonts
//go:embed node_modules/flag-icons/flags
//go:embed node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2 node_modules/@fontsource-variable/inter/files/inter-latin-ext-wght-normal.woff2
//go:embed resources/layout.html resources/login.html resources/recover.html
//go:embed resources/partials/*.html
//go:embed resources/pages/*.html
//go:embed resources/export/*.html
//go:embed resources/whatsnew.json
var embedFS embed.FS

func main() {
	// an update tries the new program with it before it replaces the one that runs
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println(settings.SLM_WEB_VERSION)
		return
	}

	exePath, err := os.Executable()
	if err != nil {
		fmt.Println("failed to get executable directory, please ensure app has sufficient permissions. aborting")
		return
	}

	router := mux.NewRouter()

	dataFolder, ok := os.LookupEnv("SLM_DATA_DIR")
	if !ok {
		dataFolder = packaged.DataFolder(exePath)
	}

	appSettings := settings.ReadSettings(dataFolder)

	logger := createLogger(appSettings.Debug)

	defer logger.Sync() // flushes buffer, if any
	sugar := logger.Sugar()

	destinationPath := filepath.Join(dataFolder, "img")
	if _, err := os.Stat(destinationPath); os.IsNotExist(err) {
		if err := os.Mkdir(destinationPath, os.ModePerm); err != nil {
			sugar.Errorf("Failed to create folder img - %v\n", err)
		}
	}

	sugar.Info("[SLM starts]")
	sugar.Infof("[Executable: %v]", exePath)
	sugar.Infof("[Data folder: %v]", dataFolder)

	app := web.CreateWeb(router, embedFS, appSettings, dataFolder, sugar)
	// docker stop, Ctrl+C or the system shutting down: what the tasks did and have left is saved
	// before the app ends, so they go on where they were once it starts again
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		app.Stop()
		logger.Sync()
		os.Exit(0)
	}()
	app.Start()

}

func createLogger(debug bool) *zap.Logger {
	var config zap.Config
	if debug {
		config = zap.NewDevelopmentConfig()
	} else {
		config = zap.NewDevelopmentConfig()
		config.Level = zap.NewAtomicLevelAt(zap.InfoLevel)
		// stack traces are only useful when debugging
		config.DisableStacktrace = true
	}
	logger, err := config.Build()
	if err != nil {
		fmt.Printf("failed to create logger - %v", err)
		panic(1)
	}
	zap.ReplaceGlobals(logger)
	return logger
}
