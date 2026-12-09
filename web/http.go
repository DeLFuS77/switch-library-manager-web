package web

import (
	"encoding/json"
	"fmt"
	"github.com/ggicci/httpin"
	"github.com/justinas/alice"
	"io/fs"
	"log"
	"net/http"
	"reflect"
	"strconv"
)

type ErrorResponse struct {
	GlobalError GlobalError  `json:"globalError"`
	FieldErrors []FieldError `json:"fieldErrors"`
}

type GlobalError struct {
	StrongMessage string `json:"strongMessage"`
	Message       string `json:"message"`
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type SuccessResponse struct {
	StrongMessage string `json:"strongMessage"`
	Message       string `json:"message"`
	// the change could not be made after all (the settings could not be saved): the page shows
	// this error instead
	failure *ErrorResponse
}

type FilteredPageData func(filter *TitleItemFilter, lang string) any
type Validate func(value any, lang string) ErrorResponse
type OnSuccess func(value any, lang string) SuccessResponse
type PageData func() any

// RequestPageData is what a page shows to the user of a request.
type RequestPageData func(r *http.Request) any

func hasErrors(errorResponse ErrorResponse) bool {
	return errorResponse.GlobalError != GlobalError{} || len(errorResponse.FieldErrors) > 0
}

func (web *Web) mustParseTemplates(fs fs.FS, fsPatterns ...string) templateSet {
	templates, err := parseTemplates(fs, fsPatterns...)
	if err != nil {
		web.sugarLogger.Error(fmt.Errorf("parsing template failed: %w", err))
		log.Fatal(err)
	}
	return templates
}

func (web *Web) render(w http.ResponseWriter, r *http.Request, templates templateSet, data any) {
	data = withAuth(data, web.authInfo(r))
	if err := templates.execute(w, web.requestLanguage(r), data); err != nil {
		web.sugarLogger.Error(fmt.Errorf("executing template failed: %w", err))
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (web *Web) HandleFiltered(pattern string, filteredPageData FilteredPageData, fs fs.FS, fsPatterns ...string) {
	web.router.Handle(pattern, web.filteredHandler(pattern, filteredPageData, fs, fsPatterns...))
}

// filteredHandler renders a page of a list of games, with the filters of its request.
func (web *Web) filteredHandler(pattern string, filteredPageData FilteredPageData, fs fs.FS, fsPatterns ...string) http.Handler {
	templates := web.mustParseTemplates(fs, fsPatterns...)

	return alice.New(httpin.NewInput(TitleItemFilter{})).ThenFunc(func(w http.ResponseWriter, r *http.Request) {
		filter := r.Context().Value(httpin.Input).(*TitleItemFilter)
		filter.Normalize()
		// the Library and the Missing games keep the console chosen from one view to the other
		if pattern == "/index.html" || pattern == "/missing.html" {
			rememberConsole(w, r, filter)
		} else if filter.Console == CONSOLE_ALL {
			filter.Console = ""
		}
		filter.player = playUser(r)
		if cookie, err := r.Cookie(recsCookie); err == nil && cookie.Value == "open" {
			filter.recsOpen = true
		}
		if cookie, err := r.Cookie(viewCookie); err == nil && cookie.Value == "table" {
			filter.tableView = true
		}
		// pages of cards: whole rows of the columns the browser shows
		if cookie, err := r.Cookie(columnsCookie); err == nil {
			if columns, err := strconv.Atoi(cookie.Value); err == nil {
				filter.FitColumns(columns)
			}
		}
		web.render(w, r, templates, filteredPageData(filter, web.requestLanguage(r)))
	})
}

func (web *Web) HandleValidated(pattern string, inputStruct interface{}, pageData RequestPageData, validate Validate, onSuccess OnSuccess, fs fs.FS, fsPatterns ...string) {
	templates := web.mustParseTemplates(fs, fsPatterns...)

	web.router.Handle(pattern, alice.New(httpin.NewInput(inputStruct)).ThenFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "GET":
			web.render(w, r, templates, pageData(r))
		case "POST":
			w.Header().Set("Content-Type", "application/json")

			value := r.Context().Value(httpin.Input)
			jsonEncoder := json.NewEncoder(w)
			lang := web.requestLanguage(r)

			if errorResponse := validate(value, lang); hasErrors(errorResponse) {
				w.WriteHeader(http.StatusBadRequest)
				jsonEncoder.Encode(errorResponse)
				return
			}

			response := onSuccess(value, lang)
			if response.failure != nil {
				w.WriteHeader(http.StatusInternalServerError)
				jsonEncoder.Encode(response.failure)
				return
			}
			jsonEncoder.Encode(response)
		default:
			web.sugarLogger.Error(fmt.Errorf("Unsupported method: %s", r.Method))
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
}

func (web *Web) Handle(pattern string, pageData PageData, fs fs.FS, fsPatterns ...string) {
	templates := web.mustParseTemplates(fs, fsPatterns...)

	web.router.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		web.render(w, r, templates, pageData())
	})
}

// withAuth fills in the Auth field of page data (promoted from GlobalPageData), so every
// page knows the user of the request without each handler passing it on.
func withAuth(data any, info AuthInfo) any {
	value := reflect.ValueOf(data)
	if value.Kind() != reflect.Struct {
		return data
	}
	copied := reflect.New(value.Type()).Elem()
	copied.Set(value)
	field := copied.FieldByName("Auth")
	if !field.IsValid() || !field.CanSet() || field.Type() != reflect.TypeOf(info) {
		return data
	}
	field.Set(reflect.ValueOf(info))
	return copied.Interface()
}
