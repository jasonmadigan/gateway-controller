package gatewayapi

import (
	"fmt"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const ControllerName = "praxis.io/gateway-controller"

type Options struct{}

func AddToScheme(scheme *runtime.Scheme) error {
	// v1 carries every kind the layer uses: gatewayclass
	return gatewayv1.Install(scheme)
}

func AddToManager(mgr ctrl.Manager, opts Options) error {
	if err := (&GatewayClassReconciler{
		Client: mgr.GetClient(),
		cache:  mgr.GetCache(),
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setup gatewayclass controller: %w", err)
	}

	return nil
}
