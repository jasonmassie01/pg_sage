# Shape failures stop the trial. Prediction differences retain downstream observations.
shape() {
    awk -F'|' -v expected="$cluster" -v pg="$version" -v stage="$stage" '
        function require(ok) {if (!ok) {print "bad row", NR, $0 > "/dev/stderr"; bad=1}}
        function table(name,fields,   n,i,parts) {
            needed["table/" name]=1
            n=split(fields,parts," ")
            for (i=1; i<=n; i++) needed["column/" name "/" parts[i]]=1
        }
        BEGIN {
            table("skew","k bucket sibling sample"); table("bands","k span")
            table("parent","k bucket sibling"); table("child","k bucket sibling")
            table("late","k bucket sibling"); table("unseen","k bucket"); table("empty_set","k")
            split("skew parent child late",names," ")
            for (i in names) needed["object/" names[i] "/" names[i] "_pair"]=1
            needed["object/skew/skew_expr"]=needed["object/bands/band_expr"]=1
            needed["expression/skew/skew_expr"]=needed["expression/bands/band_expr"]=1
            needed["meta"]=1
        }
        $1=="meta" {
            require(NF==8 && int($2/10000)==pg && ("id" $3)==("id" expected))
            require($4=="stats_lab" && $5=="off" && $6=="on")
            require($7==(pg>=17 ? 3 : 0) && $8==(pg>=19 ? 3 : 0))
            seen["meta"]++; next
        }
        $1=="table" {
            require(NF==11 && $3==($2=="parent" ? "p" : "r") && $9=="~" && $11==0)
            if (stage=="pristine") require($8=="~" && $10==0)
            seen["table/" $2]++; next
        }
        {require($4==($2=="parent" ? "t" : "f"))}
        $1=="pair" {require(NF==8); next}
        {
            require(NF==($1=="object" ? 13 : 17))
            seen[$1 "/" $2 "/" $3]++
        }
        END {
            for (k in needed) if (seen[k]!=1) {print "missing or duplicate", k; bad=1}
            for (k in seen) if (!(k in needed)) {print "unexpected", k; bad=1}
            if (bad) exit 1
        }
    ' "$sample"
}

attributes() {
    awk -F'|' -v state="$state" -v source="$major" '
        function expect(ok) {if (!ok) {print "unexpected attribute", $2, $3, NR; bad=1}}
        BEGIN {
            filled=(state=="patched" || state=="fresh")
            copied=(state=="carried" || state=="patched")
            stale=(state!="fresh")
        }
        $1=="column" || $1=="expression" {
            off=($2=="late" && $3=="k")
            want=(state!="empty" && !off && $2!="empty_set" && ($2!="unseen" || filled))
            expect($5==(off ? "t" : "f"))
            expect($6==(want ? "t" : "f"))
            if (!want) {
                for (i=7; i<=17; i++) expect($i=="~")
                next
            }
            expect($7!="~" && $8!="~" && $9!="~")
            if ($2=="skew" && $3=="k") expect($13!="~" && $14!="~")
            if ($2=="skew" && $3=="sample") expect($7==0.1 && $13!="~")
            if ($2=="skew" && ($3=="bucket" || $3=="skew_expr")) {
                a=($3=="bucket" ? 1 : 11)
                b=a+1
                expect($11==(stale ? "{" a "," b "}" : "{" b "," a "}"))
                expect($12=="{0.9,0.1}")
            }
            if ($2=="bands" && $3!="k") {
                present=(!copied || ($3=="span" && source>=17))
                fraction=($3=="span" ? "{0.2}" : "{0.25}")
                expect(($15!="~")==present && ($17!="~")==present)
                expect($16==(present ? fraction : "~"))
            }
        }
        END {if (bad) exit 42}
    ' "$sample"
}

objects() {
    # PG14 creates the unsampled data row. Default transfer retains that empty
    # row, so missing-only analysis leaves the object without a sample.
    awk -F'|' -v state="$state" -v pg="$version" -v source="$major" '
        function expect(ok) {if (!ok) {print "unexpected object or pair", NR, $2, $3; bad=1}}
        function near(a,b) {return a>b-0.000001 && a<b+0.000001}
        function add(rel,n,p) {weights[rel "/" rel "_pair/{" n "," (10*n) "}"]=p}
        BEGIN {
            placeholder=(source==14 && state!="empty" && state!="fresh")
            filled=(state=="fresh" || (state=="patched" && !placeholder))
            if (state!="empty") {
                add("skew",1,(state=="fresh" ? 0.1 : 0.9))
                add("skew",2,(state=="fresh" ? 0.9 : 0.1))
                for (i=0; i<4; i++) {add("child",i,0.25); add("parent",i,0.25)}
                if (filled) {add("late",0,0.5); add("late",1,0.5)}
            }
        }
        $1=="object" {
            want=(state!="empty" && ($2!="late" || filled))
            expr=($3 ~ /_expr$/)
            present=(want || ($2=="late" && placeholder))
            expect($5==(!present ? "absent" : (pg==14 ? "derived" : "measured")))
            expect($6==(present ? "t" : "f"))
            expect($7==(expr ? "{e}" : "{d,f,m}"))
            expect(expr ? ($13!="~") : ($8=="2 3" && $13=="~"))
            expect(($9!="~")==(!expr && want) && ($10!="~")==(!expr && want))
            expect($11==(!expr && want ? "t" : "f"))
            expect($12==(expr && want ? "1" : "~"))
        }
        $1=="pair" {
            k=$2 "/" $3 "/" $5
            expect(k in weights)
            p=weights[k]
            expect($6=="{f,f}" && near($7,p) && near($8,p*p))
            seen[k]++
        }
        END {
            for (k in weights) if (seen[k]!=1) {print "missing or duplicate pair", k; bad=1}
            if (bad) exit 42
        }
    ' "$sample"
}

normalized() {
    # Same-server comparisons include all payloads but omit cumulative activity counters.
    # Across versions compare portable fields. Keep raw data for independent inspection.
    awk -F'|' -v scope="$1" -v pg="$major" '
        BEGIN {OFS="|"}
        $1=="table" {
            print $1,$2,$3,$4,$5,$6,((scope=="copy" && pg<18) ? "~" : $7)
            next
        }
        scope=="same" {print; next}
        $1=="meta" {next}
        $1=="object" {
            print $1,$2,$3,$4,$6,$7,$8,($9!="~"),($10!="~"),$11,$12
            next
        }
        $1=="pair" {
            print $1,$2,$3,$4,$5,$6,sprintf("%.7f",$7),sprintf("%.7f",$8)
            next
        }
        $2=="bands" && ($3=="band_expr" || ($3=="span" && pg<17)) {
            print $1,$2,$3,$4,$5,$6,$7,$8,$9
            next
        }
        {print}
    ' "$2" | digest
}

compare() {
    local prior scope got want
    case "$stage:$mode" in
        between:*|fallback:*) prior=before; scope=same ;;
        pristine:default) prior=before; scope=copy ;;
        restart:*) prior=final; scope=same ;;
        *) return 0 ;;
    esac
    got=$(normalized "$scope" "$sample")
    want=$(normalized "$scope" "$root/$prior.rows")
    echo "$prefix|comparison|$scope|$prior|$want|$got"
    if [[ $got != "$want" ]]; then
        echo "$prefix|difference|catalog"
        mismatches=1
    fi
}
