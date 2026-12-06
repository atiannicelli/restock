//go:build darwin && cgo

package sysinfo

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Metal -framework Foundation
#import <Metal/Metal.h>

static unsigned long long restock_working_set(void) {
	@autoreleasepool {
		id<MTLDevice> d = MTLCreateSystemDefaultDevice();
		if (d == nil) return 0;
		return (unsigned long long)[d recommendedMaxWorkingSetSize];
	}
}
*/
import "C"

func metalWorkingSet() int64 { return int64(C.restock_working_set()) }
