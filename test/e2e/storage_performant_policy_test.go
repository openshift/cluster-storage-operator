package e2e

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes/fake"
	core "k8s.io/client-go/testing"
)

const (
	// saTestNamespace is the namespace used by the waitForServiceAccount unit tests.
	saTestNamespace = "security-policy-test-xyz"
	// fastPollInterval keeps the unit tests fast; the helper takes the interval as an
	// argument, so no package level state is mutated.
	fastPollInterval = time.Millisecond
	// unusedGetCount marks a test case whose number of API calls depends on timing and
	// is therefore not asserted.
	unusedGetCount = -1
)

var serviceAccountGroupResource = schema.GroupResource{Group: "", Resource: "serviceaccounts"}

func serviceAccountNotFound() error {
	return apierrors.NewNotFound(serviceAccountGroupResource, defaultServiceAccountName)
}

func defaultServiceAccount(namespace string) *v1.ServiceAccount {
	return &v1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      defaultServiceAccountName,
			Namespace: namespace,
		},
	}
}

func TestWaitForServiceAccount(t *testing.T) {
	forbidden := apierrors.NewForbidden(serviceAccountGroupResource, defaultServiceAccountName, errors.New("no permission"))

	tests := []struct {
		name string
		// timeout bounds the helper's own wait.
		timeout time.Duration
		// cancelCtx cancels the caller's context before the helper is called.
		cancelCtx bool
		// respond answers the n-th (1-based) ServiceAccount Get.
		respond func(attempt int) (runtime.Object, error)
		// wantGets is the expected number of Get calls, or unusedGetCount.
		wantGets int
		checkErr func(t *testing.T, err error)
	}{
		{
			name:    "succeeds without polling when the service account already exists",
			timeout: time.Minute,
			respond: func(int) (runtime.Object, error) {
				return defaultServiceAccount(saTestNamespace), nil
			},
			// The helper polls with immediate=true, so the first check happens
			// before the first tick and a ready ServiceAccount costs no delay.
			wantGets: 1,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if err != nil {
					t.Errorf("expected no error, got %v", err)
				}
			},
		},
		{
			name:    "retries NotFound until the service account is created",
			timeout: time.Minute,
			respond: func(attempt int) (runtime.Object, error) {
				if attempt <= 3 {
					return nil, serviceAccountNotFound()
				}
				return defaultServiceAccount(saTestNamespace), nil
			},
			wantGets: 4,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if err != nil {
					t.Errorf("expected no error, got %v", err)
				}
			},
		},
		{
			name:    "fails on the first attempt for an error that is not NotFound",
			timeout: time.Minute,
			respond: func(int) (runtime.Object, error) {
				return nil, forbidden
			},
			wantGets: 1,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if err == nil {
					t.Fatal("expected an error, got none")
				}
				if !apierrors.IsForbidden(err) {
					t.Errorf("expected the Forbidden error to be wrapped, got %v", err)
				}
				if wait.Interrupted(err) {
					t.Errorf("expected a hard failure rather than a timeout, got %v", err)
				}
				if !strings.Contains(err.Error(), saTestNamespace+"/"+defaultServiceAccountName) {
					t.Errorf("expected the error to name the service account, got %v", err)
				}
			},
		},
		{
			name:    "times out while the service account stays NotFound",
			timeout: 20 * time.Millisecond,
			respond: func(int) (runtime.Object, error) {
				return nil, serviceAccountNotFound()
			},
			wantGets: unusedGetCount,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if err == nil {
					t.Fatal("expected a timeout error, got none")
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("expected the deadline error to be wrapped, got %v", err)
				}
				if !wait.Interrupted(err) {
					t.Errorf("expected wait.Interrupted to recognize the error, got %v", err)
				}
				// The last observed NotFound is kept so the failure says what was missing.
				if !apierrors.IsNotFound(err) {
					t.Errorf("expected the last NotFound error to be wrapped, got %v", err)
				}
			},
		},
		{
			name:      "stops when the caller's context is already canceled",
			timeout:   time.Minute,
			cancelCtx: true,
			respond: func(int) (runtime.Object, error) {
				return nil, serviceAccountNotFound()
			},
			// immediate=true guarantees one attempt even with a canceled context.
			wantGets: 1,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				if err == nil {
					t.Fatal("expected an error for a canceled context, got none")
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("expected the canceled context to be wrapped, got %v", err)
				}
				if !strings.Contains(err.Error(), "context ended") {
					t.Errorf("expected a context failure message, got %v", err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The reactor runs inline on the polling goroutine, so gets needs no
			// synchronization.
			var gets int
			kubeClient := fake.NewSimpleClientset()
			kubeClient.PrependReactor("get", "serviceaccounts", func(core.Action) (bool, runtime.Object, error) {
				gets++
				obj, err := tc.respond(gets)
				return true, obj, err
			})

			ctx := context.Background()
			if tc.cancelCtx {
				canceledCtx, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceledCtx
			}

			err := waitForServiceAccount(ctx, kubeClient, saTestNamespace, defaultServiceAccountName, fastPollInterval, tc.timeout)
			tc.checkErr(t, err)

			if tc.wantGets != unusedGetCount && gets != tc.wantGets {
				t.Errorf("expected %d service account gets, got %d", tc.wantGets, gets)
			}
		})
	}
}
