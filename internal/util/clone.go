package util

import "reflect"

// CloneConfig copies configuration data without converting concrete Go types
// or JSON numbers. Structs with private state and runtime handles (functions,
// channels) are opaque. Map keys retain their identity.
func CloneConfig[T any](src T) T {
	var dst T
	reflect.ValueOf(&dst).Elem().Set(clones{}.copy(reflect.ValueOf(&src).Elem()))
	return dst
}

// Keep shared references within one copy, including recursive definitions.
// The compiler can then reject a recursive child with a useful error.
type reference struct {
	typ    reflect.Type
	ptr    uintptr
	length int
}

type clones map[reference]reflect.Value

func (seen clones) copy(v reflect.Value) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		return seen.copy(v.Elem())
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
		key := reference{typ: t, ptr: v.Pointer()}
		if v.Kind() == reflect.Slice {
			key.length = v.Len()
		}
		if dst, ok := seen[key]; ok {
			return dst
		}
		switch v.Kind() {
		case reflect.Pointer:
			if opaque(v.Elem()) {
				return v
			}
			dst := reflect.New(t.Elem()).Convert(t)
			seen[key] = dst
			dst.Elem().Set(seen.copy(v.Elem()))
			return dst
		case reflect.Map:
			dst := reflect.MakeMapWithSize(t, v.Len())
			seen[key] = dst
			iter := v.MapRange()
			for iter.Next() {
				dst.SetMapIndex(iter.Key(), seen.copy(iter.Value()))
			}
			return dst
		default:
			dst := reflect.MakeSlice(t, v.Len(), v.Len())
			seen[key] = dst
			for i := 0; i < v.Len(); i++ {
				dst.Index(i).Set(seen.copy(v.Index(i)))
			}
			return dst
		}
	case reflect.Array:
		dst := reflect.New(t).Elem()
		for i := 0; i < v.Len(); i++ {
			dst.Index(i).Set(seen.copy(v.Index(i)))
		}
		return dst
	case reflect.Struct:
		if opaque(v) {
			return v
		}
		dst := reflect.New(t).Elem()
		for i := 0; i < v.NumField(); i++ {
			dst.Field(i).Set(seen.copy(v.Field(i)))
		}
		return dst
	default:
		return v
	}
}

func opaque(v reflect.Value) bool {
	if v.Kind() == reflect.Struct {
		for i := 0; i < v.NumField(); i++ {
			if !v.Field(i).CanInterface() {
				return true
			}
		}
	}
	return false
}
