package nobitex

// API hosts.
const (
	DefaultBaseURL = "https://apiv2.nobitex.ir"
	TestnetBaseURL = "https://testnetapiv2.nobitex.ir"
)

// Sides of orders and trades.
const (
	SideBuy  = "buy"
	SideSell = "sell"
)

// Order types.
const (
	OrderTypeLimit      = "limit"
	OrderTypeMarket     = "market"
	OrderTypeStopLimit  = "stop_limit"
	OrderTypeStopMarket = "stop_market"
)

// Order statuses, as returned in Order.Status.
const (
	OrderStatusNew    = "New"
	OrderStatusActive = "Active"
	// OrderStatusInactive is a stop order that has not been triggered.
	OrderStatusInactive = "Inactive"
	OrderStatusDone     = "Done"
	// OrderStatusCanceled orders can be filled in part.
	OrderStatusCanceled = "Canceled"
)

// Values of APIError.Code after which an earlier order probably exists, see
// PlaceOrder.
const (
	// CodeDuplicateClientOrderID means that an open order has the ClientOrderID.
	CodeDuplicateClientOrderID = "DuplicateClientOrderId"
	// CodeDuplicateOrder means that an equal order was sent within 10 seconds.
	CodeDuplicateOrder = "DuplicateOrder"
)

// Order filters for OrdersQuery.Status.
const (
	OrdersAll = "all"
	// OrdersOpen selects New, Active and Inactive orders.
	OrdersOpen = "open"
	// OrdersDone selects orders that are filled at least in part.
	OrdersDone = "done"
	// OrdersClosed selects Done and Canceled orders.
	OrdersClosed = "close"
)

// Trade types of orders, which are also the wallet types.
const (
	TradeTypeSpot   = "spot"
	TradeTypeMargin = "margin"
	TradeTypeCredit = "credit"
	TradeTypeDebit  = "debit"
)
