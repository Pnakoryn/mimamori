// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Factory builds one instance of an adapter. It decodes and validates inst.Settings
// (Instance.Decode), keeps deps.Secret to read credentials when it connects, and contacts
// nothing: building an instance must be cheap and offline, so that `config check` and
// startup never fail on a service that is down.
type Factory[T any] func(inst Instance, deps Deps) (T, error)

// Adapter is a registered adapter type: its declaration and its factory.
type Adapter[T any] struct {
	Descriptor
	New Factory[T]
}

// Registry holds the adapter types of one kind. Adapters are compiled in and registered
// explicitly (internal/adapters lists them); there is no init-time self-registration and no
// runtime plugin loading. A Registry is safe for concurrent use.
type Registry[T any] struct {
	kind       Kind
	apiVersion int

	mu       sync.RWMutex
	adapters map[string]Adapter[T]
}

// NewRegistry returns an empty registry for adapters of kind that implement version
// apiVersion of the kind's interface.
func NewRegistry[T any](kind Kind, apiVersion int) *Registry[T] {
	return &Registry[T]{kind: kind, apiVersion: apiVersion, adapters: map[string]Adapter[T]{}}
}

// Kind is the kind of adapters the registry holds.
func (r *Registry[T]) Kind() Kind { return r.kind }

// Register adds an adapter type. It fails when the descriptor is invalid, of another kind,
// written against another interface version, has no factory or reuses a type.
func (r *Registry[T]) Register(a Adapter[T]) error {
	if err := a.Check(); err != nil {
		return err
	}
	switch {
	case a.Kind != r.kind:
		return fmt.Errorf("adapter %q is a %s adapter, not a %s adapter", a.Type, a.Kind, r.kind)
	case a.APIVersion != r.apiVersion:
		return fmt.Errorf("adapter %s %q implements interface version %d, this build has version %d",
			a.Kind, a.Type, a.APIVersion, r.apiVersion)
	case a.New == nil:
		return fmt.Errorf("adapter %s %q has no factory", a.Kind, a.Type)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.adapters[a.Type]; dup {
		return fmt.Errorf("adapter %s %q registered twice", a.Kind, a.Type)
	}
	r.adapters[a.Type] = a
	return nil
}

// MustRegister is Register for the built-in list, where a failure is a programming error.
func (r *Registry[T]) MustRegister(a Adapter[T]) {
	if err := r.Register(a); err != nil {
		panic(err)
	}
}

// Lookup returns the adapter of a type.
func (r *Registry[T]) Lookup(typ string) (Adapter[T], bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[typ]
	return a, ok
}

// Descriptors lists the registered adapter types, sorted by type.
func (r *Registry[T]) Descriptors() []Descriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Descriptor, 0, len(r.adapters))
	for _, a := range r.adapters {
		out = append(out, a.Descriptor)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

// Types lists the registered type names, sorted.
func (r *Registry[T]) Types() []string {
	ds := r.Descriptors()
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Type
	}
	return out
}

// Validate checks a kind's configured instances without building them: known types, valid
// and unique names, singletons named after their type, and the kind and order fields. It
// joins every problem into one error. Settings are validated by Build (Instance.Decode).
func (r *Registry[T]) Validate(insts []Instance) error {
	var errs []error
	names := map[string]bool{}
	for i, inst := range insts {
		where := fmt.Sprintf("%s[%d]", ConfigSection(r.kind), i)
		if inst.Name != "" {
			where += " (" + inst.Name + ")"
		}
		if inst.Kind != r.kind {
			errs = append(errs, fmt.Errorf("%s: a %s instance in the %s registry", where, inst.Kind, r.kind))
			continue
		}
		a, ok := r.Lookup(inst.Type)
		switch {
		case inst.Type == "":
			errs = append(errs, fmt.Errorf("%s: type missing (one of %s)", where, strings.Join(r.Types(), ", ")))
			continue
		case !ok:
			errs = append(errs, fmt.Errorf("%s: unknown type %q (one of %s)", where, inst.Type, strings.Join(r.Types(), ", ")))
			continue
		}
		switch {
		case !ValidName(inst.Name):
			errs = append(errs, fmt.Errorf("%s: name %q must match %s", where, inst.Name, namePattern))
		case names[inst.Name]:
			errs = append(errs, fmt.Errorf("%s: name %q used twice", where, inst.Name))
		case a.Singleton && inst.Name != inst.Type:
			errs = append(errs, fmt.Errorf("%s: %s allows one instance, named %q", where, inst.Type, inst.Type))
		}
		names[inst.Name] = true
	}
	return errors.Join(errs...)
}

// Build validates inst and builds it with its adapter's factory.
func (r *Registry[T]) Build(inst Instance, deps Deps) (T, error) {
	var zero T
	if err := r.Validate([]Instance{inst}); err != nil {
		return zero, err
	}
	a, _ := r.Lookup(inst.Type)
	v, err := a.New(inst, deps.scoped(inst, a.Credentials))
	if err != nil {
		return zero, fmt.Errorf("%s: %w", inst, err)
	}
	return v, nil
}

// BuildAll validates insts together (unique names) and builds them in order.
func (r *Registry[T]) BuildAll(insts []Instance, deps Deps) ([]T, error) {
	if err := r.Validate(insts); err != nil {
		return nil, err
	}
	out := make([]T, 0, len(insts))
	for _, inst := range insts {
		v, err := r.Build(inst, deps)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return slices.Clip(out), nil
}
