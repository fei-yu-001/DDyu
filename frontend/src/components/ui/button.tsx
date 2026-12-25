import * as React from "react"
import { Slot } from "@radix-ui/react-slot"
import { cva, type VariantProps } from "class-variance-authority"

import { cn } from "@/shared/lib/cn"

const buttonVariants = cva(
  "inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-sm font-medium transition-all duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[#4ecdc4] disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:size-4 [&_svg]:shrink-0 hover:translate-x-[1px] hover:translate-y-[1px] active:translate-x-[2px] active:translate-y-[2px] active:shadow-none cursor-pointer",
  {
    variants: {
      variant: {
        default:
          "border-2 border-dashed border-[#2c2c2c] bg-[#2c2c2c] text-[#fffef5] shadow-[3px_3px_0px_#4ecdc4] hover:bg-[#2c2c2c]/90",
        destructive:
          "border-2 border-dashed border-[#2c2c2c] bg-[#ff6b6b] text-[#2c2c2c] shadow-[3px_3px_0px_#2c2c2c] hover:bg-[#ff6b6b]/90 font-bold",
        outline:
          "border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] text-[#2c2c2c] shadow-[3px_3px_0px_#4ecdc4] hover:bg-[#f8f7f0]",
        secondary:
          "border-2 border-dashed border-[#2c2c2c] bg-[#f8f7f0] text-[#2c2c2c] shadow-[3px_3px_0px_#ffd93d] hover:bg-[#fffef5]",
        ghost:
          "border-2 border-dashed border-transparent hover:border-[#2c2c2c] hover:bg-[#f8f7f0] text-[#2c2c2c]",
        link:
          "border-0 text-[#2c2c2c] underline-offset-4 hover:underline shadow-none hover:translate-x-0 hover:translate-y-0 active:translate-x-0 active:translate-y-0",
      },
      size: {
        default: "h-8 px-3 text-xs",
        sm: "h-8 px-3 text-xs",
        lg: "h-9 px-5 text-sm",
        icon: "h-8 w-8 text-xs",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

export interface ButtonProps
  extends React.ButtonHTMLAttributes<HTMLButtonElement>,
    VariantProps<typeof buttonVariants> {
  asChild?: boolean
}

const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(
  ({ className, variant, size, asChild = false, ...props }, ref) => {
    const Comp = asChild ? Slot : "button"
    return (
      <Comp
        className={cn(buttonVariants({ variant, size, className }))}
        ref={ref}
        {...props}
      />
    )
  }
)
Button.displayName = "Button"

export { Button, buttonVariants }
