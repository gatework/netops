package operator

import "context"

// WithCatalogScope binds a discovery handler's native request-local visibility
// mechanism. Other operations have no catalog to project.
func (op Operation) WithCatalogScope(bind func(context.Context, []Operation) context.Context) Operation {
	op.catalogScope = bind
	return op
}

// ProjectCatalog restricts discovery to immutable descriptors granted by the
// host for this request. A false result means this handler has no scope hook.
func (op Operation) ProjectCatalog(ctx context.Context, visible []Operation) (context.Context, bool) {
	if op.catalogScope == nil {
		return ctx, false
	}
	return op.catalogScope(ctx, visible), true
}
