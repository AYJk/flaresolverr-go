//go:build !linux

package main

func startChildSubreaper() func() {
	return func() {}
}
