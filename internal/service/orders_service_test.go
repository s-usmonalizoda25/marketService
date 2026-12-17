package service

import (
	"context"
	"errors"
	"testing"

	"github.com/s-usmonalizoda25/marketService/internal/models"
	"github.com/s-usmonalizoda25/marketService/pkg/errs"
)

type fakeOrderRepo struct {
	orders map[uint]*models.Order
	nextID uint
}

func newFakeOrderRepo() *fakeOrderRepo {
	return &fakeOrderRepo{orders: map[uint]*models.Order{}, nextID: 1}
}

func (r *fakeOrderRepo) CreateOrder(_ context.Context, userID uint, req *models.CreateOrderRequest) (uint, error) {
	id := r.nextID
	r.nextID++
	r.orders[id] = &models.Order{ID: id, UserID: userID, Product: req.Product, Price: req.Price, Status: models.StatusNew}
	return id, nil
}

func (r *fakeOrderRepo) GetOrderById(_ context.Context, id uint) (*models.Order, error) {
	o, ok := r.orders[id]
	if !ok {
		return nil, errs.ErrOrderNotFound
	}
	cp := *o
	return &cp, nil
}

func (r *fakeOrderRepo) GetOrdersByUserID(context.Context, uint) ([]models.Order, error) {
	return nil, nil
}

func (r *fakeOrderRepo) UpdateOrderStatus(_ context.Context, id uint, st models.OrderStatus) error {
	r.orders[id].Status = st
	return nil
}

func (r *fakeOrderRepo) DeleteOrder(_ context.Context, id uint) error {
	delete(r.orders, id)
	return nil
}

func (r *fakeOrderRepo) GetAllOrders(context.Context) ([]models.Order, error) { return nil, nil }

const (
	owner    uint = 1
	stranger uint = 2
	admin    uint = 3
)

func newOrder(t *testing.T) (*MyOrderService, *fakeOrderRepo, uint) {
	t.Helper()
	repo := newFakeOrderRepo()
	svc := NewMyOrderService(repo)
	id, err := svc.CreateOrder(context.Background(), owner, &models.CreateOrderRequest{Product: "Keyboard", Price: 250})
	if err != nil {
		t.Fatal(err)
	}
	return svc, repo, id
}

func TestCreateOrder_Validation(t *testing.T) {
	svc := NewMyOrderService(newFakeOrderRepo())
	if _, err := svc.CreateOrder(context.Background(), owner, &models.CreateOrderRequest{Price: 10}); !errors.Is(err, errs.ErrEmptyProductStatus) {
		t.Fatalf("empty product: got %v", err)
	}
	if _, err := svc.CreateOrder(context.Background(), owner, &models.CreateOrderRequest{Product: "x", Price: 0}); !errors.Is(err, errs.ErrInvalidOrderPrice) {
		t.Fatalf("zero price: got %v", err)
	}
}

func TestUpdateOrderStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("admin can move someone else's order", func(t *testing.T) {
		svc, repo, id := newOrder(t)
		// Регрессия: раньше админ получал «access denied» на чужих заказах.
		if err := svc.UpdateOrderStatus(ctx, admin, "admin", id, models.StatusInProgress); err != nil {
			t.Fatalf("admin update failed: %v", err)
		}
		if repo.orders[id].Status != models.StatusInProgress {
			t.Fatal("status not changed")
		}
	})

	t.Run("stranger cannot touch the order", func(t *testing.T) {
		svc, _, id := newOrder(t)
		if err := svc.UpdateOrderStatus(ctx, stranger, "user", id, models.StatusCanceled); !errors.Is(err, errs.ErrAccessDenied) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("owner can only cancel", func(t *testing.T) {
		svc, _, id := newOrder(t)
		if err := svc.UpdateOrderStatus(ctx, owner, "user", id, models.StatusDone); !errors.Is(err, errs.ErrAccessDenied) {
			t.Fatalf("owner set done: got %v", err)
		}
		if err := svc.UpdateOrderStatus(ctx, owner, "user", id, models.StatusCanceled); err != nil {
			t.Fatalf("owner cancel failed: %v", err)
		}
	})

	t.Run("owner cannot cancel order in progress", func(t *testing.T) {
		svc, _, id := newOrder(t)
		_ = svc.UpdateOrderStatus(ctx, admin, "admin", id, models.StatusInProgress)
		if err := svc.UpdateOrderStatus(ctx, owner, "user", id, models.StatusCanceled); !errors.Is(err, errs.ErrCannotCancelOrder) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("unknown status", func(t *testing.T) {
		svc, _, id := newOrder(t)
		if err := svc.UpdateOrderStatus(ctx, admin, "admin", id, "lost"); !errors.Is(err, errs.ErrInvalidStatus) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestGetOrderById_OnlyOwner(t *testing.T) {
	svc, _, id := newOrder(t)
	if _, err := svc.GetOrderById(context.Background(), stranger, id); !errors.Is(err, errs.ErrAccessDenied) {
		t.Fatalf("got %v", err)
	}
	if _, err := svc.GetOrderById(context.Background(), owner, 999); !errors.Is(err, errs.ErrOrderNotFound) {
		t.Fatalf("got %v", err)
	}
}
