package k8sdeployer

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// Canonical Gateway API v1.2+ names.
const (
	GatewayClassName        = "aiops-traefik"
	TraefikControllerName   = "traefik.io/gateway-controller"
	PlatformGatewayName     = "aiops-gateway"
	GatewayAPIGroup         = "gateway.networking.k8s.io"
	GatewayAPIStandardVer   = "v1.2.1"
)

// HTTPRouteSpec describes an infinite-repo Gateway API HTTPRoute with PathPrefix rewrite
// and weighted stable/canary backends (`https://{dev,stage,prod}.<domain>/<repo>/`).
type HTTPRouteSpec struct {
	Namespace    string
	Owner        string
	Repo         string
	BaseDomain   string
	ServicePort  int32
	StableWeight int32
	CanaryWeight int32
	FencingToken uint64
}

// BuildTraefikGatewayClass constructs the GatewayClass for Traefik v3 Kubernetes Gateway provider.
func BuildTraefikGatewayClass() *gatewayv1.GatewayClass {
	return &gatewayv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: GatewayClassName,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: gatewayv1.GatewayClassSpec{
			ControllerName: gatewayv1.GatewayController(TraefikControllerName),
		},
	}
}

// BuildPlatformGateway constructs the single shared Gateway (`traefik/aiops-gateway`)
// terminating TLS with `traefik/aiops-wildcard-tls` and allowing routes from all namespaces
// (`allowedRoutes.namespaces.from: All`) to avoid cross-namespace ReferenceGrant failures.
func BuildPlatformGateway(domain string) *gatewayv1.Gateway {
	d := normalizeDomain(domain)
	fromAll := gatewayv1.NamespacesFromAll
	tlsTerminate := gatewayv1.TLSModeTerminate
	wildcardHost := gatewayv1.Hostname("*." + d)
	secretKind := gatewayv1.Kind("Secret")
	coreGroup := gatewayv1.Group("")

	return &gatewayv1.Gateway{
		ObjectMeta: metav1.ObjectMeta{
			Name:      PlatformGatewayName,
			Namespace: NamespaceTraefik,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: gatewayv1.GatewaySpec{
			GatewayClassName: gatewayv1.ObjectName(GatewayClassName),
			Listeners: []gatewayv1.Listener{
				{
					Name:     "https",
					Protocol: gatewayv1.HTTPSProtocolType,
					Port:     gatewayv1.PortNumber(443),
					Hostname: &wildcardHost,
					TLS: &gatewayv1.ListenerTLSConfig{
						Mode: &tlsTerminate,
						CertificateRefs: []gatewayv1.SecretObjectReference{
							{
								Group: &coreGroup,
								Kind:  &secretKind,
								Name:  gatewayv1.ObjectName(SecretWildcardTLS),
							},
						},
					},
					AllowedRoutes: &gatewayv1.AllowedRoutes{
						Namespaces: &gatewayv1.RouteNamespaces{
							From: &fromAll,
						},
					},
				},
				{
					Name:     "http",
					Protocol: gatewayv1.HTTPProtocolType,
					Port:     gatewayv1.PortNumber(80),
					Hostname: &wildcardHost,
					AllowedRoutes: &gatewayv1.AllowedRoutes{
						Namespaces: &gatewayv1.RouteNamespaces{
							From: &fromAll,
						},
					},
				},
			},
		},
	}
}

// BuildRepoHTTPRoute builds an infinite-repo Gateway API HTTPRoute (`route-<repo>`) mapping
// `https://<env>.<domain>/<repo>` with URLRewrite `ReplacePrefixMatch: /` and weighted
// `<repo>-stable` / `<repo>-canary` backends.
func BuildRepoHTTPRoute(spec HTTPRouteSpec) *gatewayv1.HTTPRoute {
	d := normalizeDomain(spec.BaseDomain)
	repoSafe := sanitizeK8sName(spec.Repo)
	port := spec.ServicePort
	if port <= 0 {
		port = 80
	}
	stableWeight := spec.StableWeight
	canaryWeight := spec.CanaryWeight
	if stableWeight == 0 && canaryWeight == 0 {
		stableWeight = 100
	}

	pathType := gatewayv1.PathMatchPathPrefix
	pathValue := "/" + repoSafe
	replacePrefix := "/"
	parentNS := gatewayv1.Namespace(NamespaceTraefik)

	annotations := map[string]string{}
	if spec.FencingToken > 0 {
		annotations[AnnotationFencingToken] = strconv.FormatUint(spec.FencingToken, 10)
	}

	labels := map[string]string{
		LabelRepo:      repoSafe,
		LabelEnv:       spec.Namespace,
		LabelManagedBy: ManagedByValue,
	}
	if spec.Owner != "" {
		labels[LabelOwner] = sanitizeK8sName(spec.Owner)
	}

	route := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:        RouteName(spec.Repo),
			Namespace:   spec.Namespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: gatewayv1.HTTPRouteSpec{
			CommonRouteSpec: gatewayv1.CommonRouteSpec{
				ParentRefs: []gatewayv1.ParentReference{
					{
						Name:      gatewayv1.ObjectName(PlatformGatewayName),
						Namespace: &parentNS,
					},
				},
			},
			Hostnames: []gatewayv1.Hostname{
				gatewayv1.Hostname(fmt.Sprintf("%s.%s", spec.Namespace, d)),
			},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Matches: []gatewayv1.HTTPRouteMatch{
						{
							Path: &gatewayv1.HTTPPathMatch{
								Type:  &pathType,
								Value: &pathValue,
							},
						},
					},
					Filters: []gatewayv1.HTTPRouteFilter{
						{
							Type: gatewayv1.HTTPRouteFilterURLRewrite,
							URLRewrite: &gatewayv1.HTTPURLRewriteFilter{
								Path: &gatewayv1.HTTPPathModifier{
									Type:               gatewayv1.PrefixMatchHTTPPathModifier,
									ReplacePrefixMatch: &replacePrefix,
								},
							},
						},
					},
				},
			},
		},
	}

	setHTTPRouteWeights(route, repoSafe+"-stable", repoSafe+"-canary", port, stableWeight, canaryWeight)
	return route
}

// BuildPlatformHostHTTPRoute builds a host-based Gateway API HTTPRoute for core platform UIs
// (`gitea.<domain>`, `ui.<domain>`, `code.<domain>`, `grafana.<domain>`).
func BuildPlatformHostHTTPRoute(name, namespace, hostname, serviceName string, servicePort int32) *gatewayv1.HTTPRoute {
	parentNS := gatewayv1.Namespace(NamespaceTraefik)
	pathType := gatewayv1.PathMatchPathPrefix
	rootPath := "/"
	port := gatewayv1.PortNumber(servicePort)
	weight := int32(100)

	return &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: gatewayv1.HTTPRouteSpec{
			CommonRouteSpec: gatewayv1.CommonRouteSpec{
				ParentRefs: []gatewayv1.ParentReference{
					{
						Name:      gatewayv1.ObjectName(PlatformGatewayName),
						Namespace: &parentNS,
					},
				},
			},
			Hostnames: []gatewayv1.Hostname{gatewayv1.Hostname(hostname)},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Matches: []gatewayv1.HTTPRouteMatch{
						{
							Path: &gatewayv1.HTTPPathMatch{
								Type:  &pathType,
								Value: &rootPath,
							},
						},
					},
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: gatewayv1.ObjectName(serviceName),
									Port: &port,
								},
								Weight: &weight,
							},
						},
					},
				},
			},
		},
	}
}

func setHTTPRouteWeights(route *gatewayv1.HTTPRoute, stableSvc, canarySvc string, port, stableWeight, canaryWeight int32) {
	if len(route.Spec.Rules) == 0 {
		route.Spec.Rules = []gatewayv1.HTTPRouteRule{{}}
	}
	p := gatewayv1.PortNumber(port)
	sw := stableWeight
	cw := canaryWeight
	refs := []gatewayv1.HTTPBackendRef{
		{
			BackendRef: gatewayv1.BackendRef{
				BackendObjectReference: gatewayv1.BackendObjectReference{
					Name: gatewayv1.ObjectName(stableSvc),
					Port: &p,
				},
				Weight: &sw,
			},
		},
	}
	if canaryWeight > 0 {
		refs = append(refs, gatewayv1.HTTPBackendRef{
			BackendRef: gatewayv1.BackendRef{
				BackendObjectReference: gatewayv1.BackendObjectReference{
					Name: gatewayv1.ObjectName(canarySvc),
					Port: &p,
				},
				Weight: &cw,
			},
		})
	}
	route.Spec.Rules[0].BackendRefs = refs
}

func httpRouteToState(route *gatewayv1.HTTPRoute) *HTTPRouteState {
	hosts := make([]string, 0, len(route.Spec.Hostnames))
	for _, h := range route.Spec.Hostnames {
		hosts = append(hosts, string(h))
	}
	fencing, _ := parseFencingToken(route.Annotations)
	st := &HTTPRouteState{
		Name:            route.Name,
		Namespace:       route.Namespace,
		Hostnames:       hosts,
		FencingToken:    fencing,
		ResourceVersion: route.ResourceVersion,
	}
	if len(route.Spec.Rules) > 0 {
		rule := route.Spec.Rules[0]
		if len(rule.Matches) > 0 && rule.Matches[0].Path != nil && rule.Matches[0].Path.Value != nil {
			st.PathPrefix = *rule.Matches[0].Path.Value
		}
		for _, f := range rule.Filters {
			if f.Type == gatewayv1.HTTPRouteFilterURLRewrite && f.URLRewrite != nil && f.URLRewrite.Path != nil && f.URLRewrite.Path.ReplacePrefixMatch != nil {
				st.RewritePrefix = *f.URLRewrite.Path.ReplacePrefixMatch
			}
		}
		for _, br := range rule.BackendRefs {
			var port int32
			if br.Port != nil {
				port = int32(*br.Port)
			}
			var weight int32 = 1
			if br.Weight != nil {
				weight = *br.Weight
			}
			st.Backends = append(st.Backends, BackendWeight{
				ServiceName: string(br.Name),
				Port:        port,
				Weight:      weight,
			})
		}
	}
	return st
}

// ApplyGatewayClass idempotently creates or updates a GatewayClass.
func (c *Client) ApplyGatewayClass(ctx context.Context, gc *gatewayv1.GatewayClass) error {
	if c.gw == nil {
		return ErrGatewayClientUnavailable
	}
	existing, err := c.gw.GatewayV1().GatewayClasses().Get(ctx, gc.Name, metav1.GetOptions{})
	if err == nil {
		gc.ResourceVersion = existing.ResourceVersion
		_, err = c.gw.GatewayV1().GatewayClasses().Update(ctx, gc, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.gw.GatewayV1().GatewayClasses().Create(ctx, gc, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply gatewayclass %s: %w", gc.Name, err)
	}
	return nil
}

// ApplyGateway idempotently creates or updates a Gateway.
func (c *Client) ApplyGateway(ctx context.Context, gw *gatewayv1.Gateway) error {
	if c.gw == nil {
		return ErrGatewayClientUnavailable
	}
	existing, err := c.gw.GatewayV1().Gateways(gw.Namespace).Get(ctx, gw.Name, metav1.GetOptions{})
	if err == nil {
		gw.ResourceVersion = existing.ResourceVersion
		_, err = c.gw.GatewayV1().Gateways(gw.Namespace).Update(ctx, gw, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.gw.GatewayV1().Gateways(gw.Namespace).Create(ctx, gw, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply gateway %s/%s: %w", gw.Namespace, gw.Name, err)
	}
	return nil
}

// ApplyHTTPRoute idempotently creates or updates a Gateway API HTTPRoute.
func (c *Client) ApplyHTTPRoute(ctx context.Context, route *gatewayv1.HTTPRoute) error {
	if c.gw == nil {
		return ErrGatewayClientUnavailable
	}
	if strings.TrimSpace(route.Namespace) == "" {
		return fmt.Errorf("%w: httproute namespace is required", ErrInvalidNamespace)
	}
	existing, err := c.gw.GatewayV1().HTTPRoutes(route.Namespace).Get(ctx, route.Name, metav1.GetOptions{})
	if err == nil {
		if incomingToken, ok := parseFencingToken(route.Annotations); ok {
			if err := checkFencingToken(existing.Annotations, incomingToken); err != nil {
				return err
			}
		}
		route.ResourceVersion = existing.ResourceVersion
		_, err = c.gw.GatewayV1().HTTPRoutes(route.Namespace).Update(ctx, route, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.gw.GatewayV1().HTTPRoutes(route.Namespace).Create(ctx, route, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply httproute %s/%s: %w", route.Namespace, route.Name, err)
	}
	return nil
}
