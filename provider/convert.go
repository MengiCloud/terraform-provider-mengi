package provider

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"
)

// Framework values to and from the generated client's optional fields. A
// null framework value becomes an explicit JSON null, which the API reads as
// "clear this setting"; an absent or null API value becomes a null.

func nullableString(v types.String) nullable.Nullable[string] {
	if v.IsNull() {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(v.ValueString())
}

func nullableEnum[T ~string](v types.String) nullable.Nullable[T] {
	if v.IsNull() {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(T(v.ValueString()))
}

func nullableInt(v types.Int64) nullable.Nullable[int] {
	if v.IsNull() {
		return nullable.NewNullNullable[int]()
	}
	return nullable.NewNullableWithValue(int(v.ValueInt64()))
}

func nullableFloat(v types.Float64) nullable.Nullable[float64] {
	if v.IsNull() {
		return nullable.NewNullNullable[float64]()
	}
	return nullable.NewNullableWithValue(v.ValueFloat64())
}

func nullableBool(v types.Bool) nullable.Nullable[bool] {
	if v.IsNull() {
		return nullable.NewNullNullable[bool]()
	}
	return nullable.NewNullableWithValue(v.ValueBool())
}

func stringValue(n nullable.Nullable[string]) types.String {
	if v, err := n.Get(); err == nil {
		return types.StringValue(v)
	}
	return types.StringNull()
}

func enumValue[T ~string](n nullable.Nullable[T]) types.String {
	if v, err := n.Get(); err == nil {
		return types.StringValue(string(v))
	}
	return types.StringNull()
}

func intValue(n nullable.Nullable[int]) types.Int64 {
	if v, err := n.Get(); err == nil {
		return types.Int64Value(int64(v))
	}
	return types.Int64Null()
}

func floatValue(n nullable.Nullable[float64]) types.Float64 {
	if v, err := n.Get(); err == nil {
		return types.Float64Value(v)
	}
	return types.Float64Null()
}

func boolValue(n nullable.Nullable[bool]) types.Bool {
	if v, err := n.Get(); err == nil {
		return types.BoolValue(v)
	}
	return types.BoolNull()
}

// uuidString is the text of an optional UUID, or null.
func uuidString[T fmt.Stringer](n nullable.Nullable[T]) types.String {
	if v, err := n.Get(); err == nil {
		return types.StringValue(v.String())
	}
	return types.StringNull()
}
