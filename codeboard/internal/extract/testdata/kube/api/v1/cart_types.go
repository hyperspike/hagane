package v1

// CartSpec is the desired state of a Cart.
type CartSpec struct {
	// Items are the cart's line items.
	Items []string `json:"items,omitempty"`
}

// Cart is a shopping cart.
// +kubebuilder:object:root=true
type Cart struct {
	Spec CartSpec `json:"spec,omitempty"`
}

type cartList struct{}
