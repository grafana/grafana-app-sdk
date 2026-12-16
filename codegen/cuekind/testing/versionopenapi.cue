package testing

// versionOpenAPIManifest has a cluster-scoped kind, a namespaced kind with a status,
// and custom routes whose operationIds do not collide with a kind's standard calls.
versionOpenAPIManifest: {
	appName: "versionopenapi"
	versions: {
		"v1": versionOpenAPIV1
	}
}

versionOpenAPIV1: {
	kinds: [{
		kind:   "Widget"
		plural: "widgets"
		schema: {
			spec: {
				size: int
			}
			status: {
				ready: bool
			}
		}
		routes: {
			"/rotate": {
				"POST": {
					name: "createWidgetRotation"
					response: {
						degrees: int
					}
				}
			}
		}
	}, {
		kind:   "Gadget"
		plural: "gadgets"
		scope:  "Cluster"
		schema: {
			spec: {
				name: string
			}
		}
	}]
	routes: {
		namespaced: {
			"/summary": {
				"GET": {
					name: "getSummary"
					response: {
						count: int
					}
				}
			}
		}
	}
}
