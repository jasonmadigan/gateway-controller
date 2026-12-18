package attach

import (
	"fmt"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func describeKind(group gatewayv1.Group, kind gatewayv1.Kind) string {
	if group == groupCore {
		return string(kind)
	}
	return fmt.Sprintf("%s/%s", group, kind)
}
