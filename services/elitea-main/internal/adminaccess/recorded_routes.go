package adminaccess

// CurrentRecordedRoute answers the route a recorded one has now: the route of
// a row that the audit wrote before the console had its name, or the route
// itself. It reads history; no request is answered by it. It goes with
// recorded_routes_translation.go, 90 days after the release that carries both.
func CurrentRecordedRoute(route string) string {
	if current, ok := recordedRouteTranslation[RoutePattern(route)]; ok {
		return current
	}
	return route
}
