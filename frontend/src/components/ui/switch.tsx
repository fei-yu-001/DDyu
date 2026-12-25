"use client"

import * as React from "react"
import * as SwitchPrimitives from "@radix-ui/react-switch"

import { cn } from "@/shared/lib/cn"

const Switch = React.forwardRef<
  React.ElementRef<typeof SwitchPrimitives.Root>,
  React.ComponentPropsWithoutRef<typeof SwitchPrimitives.Root>
>(({ className, ...props }, ref) => (
  <SwitchPrimitives.Root
    className={cn(
      "peer inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-sm border-2 border-dashed border-[#2c2c2c] transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[#4ecdc4] disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:bg-[#ffd93d] data-[state=unchecked]:bg-[#f8f7f0]",
      className
    )}
    {...props}
    ref={ref}
  >
    <SwitchPrimitives.Thumb
      className={cn(
        "pointer-events-none block size-3.5 rounded-sm border border-dashed border-[#2c2c2c] bg-[#2c2c2c] shadow-[1px_1px_0px_#4ecdc4] transition-transform data-[state=checked]:translate-x-4 data-[state=unchecked]:translate-x-0.5"
      )}
    />
  </SwitchPrimitives.Root>
))
Switch.displayName = SwitchPrimitives.Root.displayName

export { Switch }
