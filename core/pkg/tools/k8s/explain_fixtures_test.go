package k8s

import "strconv"

// deploymentDoc is a small apps/v1 OpenAPI v3 document: Deployment with a
// strategy, a pod template reaching containers, and metadata labels.
const deploymentDoc = `{
 "components": {"schemas": {
  "io.k8s.api.apps.v1.Deployment": {
   "description": "Deployment enables declarative updates.",
   "type": "object",
   "required": ["spec"],
   "properties": {
    "apiVersion": {"type": "string", "description": "API version."},
    "kind": {"type": "string"},
    "metadata": {"allOf": [{"$ref": "#/components/schemas/io.k8s.apimachinery.ObjectMeta"}], "description": "Standard metadata."},
    "spec": {"$ref": "#/components/schemas/io.k8s.api.apps.v1.DeploymentSpec"}
   },
   "x-kubernetes-group-version-kind": [{"group": "apps", "kind": "Deployment", "version": "v1"}]
  },
  "io.k8s.api.apps.v1.DeploymentSpec": {
   "description": "Spec of a Deployment.",
   "type": "object",
   "required": ["selector", "template"],
   "properties": {
    "replicas": {"type": "integer", "description": "Desired replicas."},
    "strategy": {"allOf": [{"$ref": "#/components/schemas/io.k8s.api.apps.v1.DeploymentStrategy"}], "description": "Update strategy."},
    "selector": {"type": "object"},
    "template": {"$ref": "#/components/schemas/io.k8s.api.core.v1.PodTemplateSpec"}
   }
  },
  "io.k8s.api.apps.v1.DeploymentStrategy": {
   "description": "Strategy type.",
   "type": "object",
   "properties": {
    "rollingUpdate": {"allOf": [{"$ref": "#/components/schemas/io.k8s.api.apps.v1.RollingUpdateDeployment"}], "description": "Rolling update config."},
    "type": {"type": "string", "description": "Type of deployment."}
   }
  },
  "io.k8s.api.apps.v1.RollingUpdateDeployment": {
   "description": "Spec to control the desired behavior of rolling update.",
   "type": "object",
   "properties": {
    "maxSurge": {"allOf": [{"$ref": "#/components/schemas/io.k8s.apimachinery.pkg.util.intstr.IntOrString"}], "description": "The maximum number of pods above the desired number."},
    "maxUnavailable": {"$ref": "#/components/schemas/io.k8s.apimachinery.pkg.util.intstr.IntOrString"}
   }
  },
  "io.k8s.apimachinery.pkg.util.intstr.IntOrString": {
   "description": "IntOrString is a type that can hold an int32 or a string.",
   "format": "int-or-string",
   "oneOf": [{"type": "integer"}, {"type": "string"}]
  },
  "io.k8s.api.core.v1.PodTemplateSpec": {
   "type": "object",
   "properties": {"spec": {"$ref": "#/components/schemas/io.k8s.api.core.v1.PodSpec"}}
  },
  "io.k8s.api.core.v1.PodSpec": {
   "type": "object",
   "properties": {"containers": {"type": "array", "items": {"$ref": "#/components/schemas/io.k8s.api.core.v1.Container"}}}
  },
  "io.k8s.api.core.v1.Container": {
   "type": "object",
   "required": ["name"],
   "properties": {"name": {"type": "string", "description": "Container name."}, "image": {"type": "string"}}
  },
  "io.k8s.apimachinery.ObjectMeta": {
   "type": "object",
   "properties": {
    "name": {"type": "string"},
    "labels": {"type": "object", "additionalProperties": {"type": "string"}, "description": "Labels."}
   }
  }
 }}
}`

// widgetDoc is an example.com/v1 CRD document with a self-referencing Node.
const widgetDoc = `{
 "components": {"schemas": {
  "com.example.v1.Widget": {
   "type": "object",
   "properties": {"spec": {"$ref": "#/components/schemas/com.example.v1.Node"}},
   "x-kubernetes-group-version-kind": [{"group": "example.com", "kind": "Widget", "version": "v1"}]
  },
  "com.example.v1.Node": {
   "type": "object",
   "properties": {
    "name": {"type": "string"},
    "children": {"type": "array", "items": {"$ref": "#/components/schemas/com.example.v1.Node"}}
   }
  }
 }}
}`

// chainDoc nests objects deeper than MaxExplainDepth.
func chainDoc() string {
	doc := `{"components": {"schemas": {
  "c.Root": {"type": "object", "properties": {"next": {"$ref": "#/components/schemas/c.L0"}},
   "x-kubernetes-group-version-kind": [{"group": "example.com", "kind": "Widget", "version": "v1"}]},`
	for i := 0; i < MaxExplainDepth+2; i++ {
		doc += `"c.L` + strconv.Itoa(i) + `": {"type": "object", "properties": {"next": {"$ref": "#/components/schemas/c.L` + strconv.Itoa(i+1) + `"}}},`
	}
	return doc + `"c.L` + strconv.Itoa(MaxExplainDepth+2) + `": {"type": "object", "properties": {"leaf": {"type": "string"}}}}}}`
}
