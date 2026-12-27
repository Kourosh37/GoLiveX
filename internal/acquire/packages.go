package acquire

import (
	_ "embed"
	"encoding/json"
)

type Repository struct{ Kind, Provider, Base, Probe string }

//go:embed packages.json
var packageData []byte
var Repositories []Repository

func init() {
	if err := json.Unmarshal(packageData, &Repositories); err != nil {
		panic(err)
	}
}
func Bases(kind string) []string {
	var urls []string
	for _, repo := range Repositories {
		if repo.Kind == kind {
			urls = append(urls, repo.Base)
		}
	}
	return urls
}
func Registries() map[string][]string {
	result := map[string][]string{}
	for upstream, list := range mirrors {
		result[upstream] = append([]string{upstream}, list...)
	}
	return result
}
