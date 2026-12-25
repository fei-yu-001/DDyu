import * as React from "react"
import { cva, type VariantProps } from "class-variance-authority"

import { cn } from "@/shared/lib/cn"

const badgeVariants = cva(
  "inline-flex h-5 items-center justify-center rounded-sm border-2 border-dashed border-[#2c2c2c] px-1.5 py-0 text-[11px] font-sans font-medium leading-none transition-all focus:outline-none focus:ring-2 focus:ring-[#4ecdc4]",
  {
    variants: {
      variant: {
        default:
          "bg-[#ffd93d] text-[#2c2c2c] shadow-[1px_1px_0px_#2c2c2c]",
        secondary:
          "bg-[#f8f7f0] text-[#2c2c2c] shadow-[1px_1px_0px_#4ecdc4]",
        destructive:
          "bg-[#ff6b6b] text-[#2c2c2c] shadow-[1px_1px_0px_#2c2c2c]",
        outline:
          "bg-[#fffef5] text-[#2c2c2c] shadow-[1px_1px_0px_#4ecdc4]",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  }
)

export interface BadgeProps
  extends React.HTMLAttributes<HTMLDivElement>,
    VariantProps<typeof badgeVariants> {}

function Badge({ className, variant, ...props }: BadgeProps) {
  return (
    <div className={cn(badgeVariants({ variant }), className)} {...props} />
  )
}

export { Badge, badgeVariants }
