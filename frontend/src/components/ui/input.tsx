import * as React from "react"

import { cn } from "@/shared/lib/cn"

const Input = React.forwardRef<HTMLInputElement, React.ComponentProps<"input">>(
  ({ className, type, ...props }, ref) => {
    return (
      <input
        type={type}
        className={cn(
          "flex h-8 w-full rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] px-3 py-1 text-xs text-[#2c2c2c] font-sans shadow-[3px_3px_0px_#4ecdc4] transition-all placeholder:text-[#666666]/70 focus-visible:outline-none focus-visible:shadow-[3px_3px_0px_#ffd93d] focus-visible:translate-x-[1px] focus-visible:translate-y-[1px] disabled:cursor-not-allowed disabled:opacity-50",
          className
        )}
        ref={ref}
        {...props}
      />
    )
  }
)
Input.displayName = "Input"

export { Input }
